// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package cmd handles the gopls command line.
// It contains a handler for each of the modes, along with all the flag handling
// and the command line output format.
package cmd

import (
	"context"
	"flag"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"golang.org/x/tools/gopls/internal/cache"
	"golang.org/x/tools/gopls/internal/lsprpc"
	"golang.org/x/tools/gopls/internal/protocol"
	protocolcommand "golang.org/x/tools/gopls/internal/protocol/command"
	"golang.org/x/tools/gopls/internal/protocol/semtok"
	"golang.org/x/tools/gopls/internal/server"
	"golang.org/x/tools/gopls/internal/settings"
	"golang.org/x/tools/gopls/internal/util/browser"
	"golang.org/x/tools/gopls/internal/util/bug"
	versionpkg "golang.org/x/tools/gopls/internal/version"
	"golang.org/x/tools/internal/collection/set"
	"golang.org/x/tools/internal/diff"
	"golang.org/x/tools/internal/jsonrpc2"
	"golang.org/x/tools/internal/moreslices"
)

// application represents the root gopls command and coordinates subcommand dispatch.
type application struct {
	// Core application flags

	// Embed the basic profiling flags supported by the tool package
	ProfileFlags

	// We include the server configuration directly for now, so the flags work
	// even without the verb.
	// TODO: Remove this when we stop allowing the serve verb by default.
	serve serve

	// the options configuring function to invoke when building a server
	options func(*settings.Options)

	// Remote LSP client connection flags.
	RemoteFlags

	// Verbose enables verbose logging.
	Verbose bool `flag:"v,verbose" help:"verbose output"`

	// VeryVerbose enables a higher level of verbosity in logging output.
	VeryVerbose bool `flag:"vv,veryverbose" help:"very verbose output"`

	// OTel specifies the OpenTelemetry collector endpoint (e.g. http://localhost:4318).
	OTel string `flag:"otel" help:"export telemetry to specified OpenTelemetry collector address (e.g. http://localhost:4318)"`

	// PrepareOptions is called to update the options when a new view is built.
	// It is primarily to allow the behavior of gopls to be modified by hooks.
	PrepareOptions func(*settings.Options)

	// editFlags holds flags that control how file edit operations
	// are applied, in particular when the server makes an ApplyEdits
	// downcall to the client. Present only for commands that apply edits.
	editFlags *EditFlags

	// applyEdit, if non-nil, handles workspace/applyEdit requests from the
	// server in place of editFlags. 'gopls lsp' uses it to print edits
	// instead of applying them. It must be set before connect.
	applyEdit func(context.Context, *protocol.ApplyWorkspaceEditParams) (*protocol.ApplyWorkspaceEditResult, error)
}

// EditFlags defines flags common to {code{action,lens},format,imports,rename}
// that control how edits are applied to the client's files.
//
// The type is exported for flag reflection.
//
// The -write, -diff, and -list flags are orthogonal but any
// of them suppresses the default behavior, which is to print
// the edited file contents.
type EditFlags struct {
	Write    bool `flag:"w,write" help:"write edited content to source files"`
	Preserve bool `flag:"preserve" help:"with -write, make copies of original files"`
	Diff     bool `flag:"d,diff" help:"display diffs instead of edited file content"`
	List     bool `flag:"l,list" help:"display names of edited files"`
}

// RemoteFlags defines the set of flags for the forward mode.
//
// These flags apply to every subcommand that connects to a server: 'serve'
// forwards the LSP to the remote, and the other subcommands issue their LSP
// requests to it. The 'gopls remote' subcommands are the exception: they
// inspect a running daemon, and never start one.
type RemoteFlags struct {
	Remote string `flag:"remote" help:"forward all commands to a remote lsp specified by this flag. With no special prefix, this is assumed to be a TCP address. If prefixed by 'unix;', the subsequent address is assumed to be a unix domain socket. If 'auto', or prefixed by 'auto;', the remote address is automatically resolved based on the executing environment, and the daemon is started if it is not already running."`

	// The following flags are used with -remote=auto mode.
	// They configure the daemon at the time it is started, and have no
	// effect if it is already running.
	RemoteDebug         string        `flag:"remote.debug" help:"when used with -remote=auto, the -debug value used to start the daemon"`
	RemoteListenTimeout time.Duration `flag:"remote.listen.timeout" help:"when used with -remote=auto, the -listen.timeout value used to start the daemon"`

	RemoteLogfile string `flag:"remote.logfile" help:"when used with -remote=auto, the -logfile value used to start the daemon"`
}

func (r *RemoteFlags) remoteArgs(network, address string) []string {
	args := []string{
		"serve",
		"-listen", fmt.Sprintf(`%s;%s`, network, address),
	}
	if r.RemoteDebug != "" {
		args = append(args, "-debug", r.RemoteDebug)
	}
	timeout := r.RemoteListenTimeout
	if timeout == 0 {
		timeout = 1 * time.Minute
	}
	args = append(args, "-listen.timeout", timeout.String())
	if r.RemoteLogfile != "" {
		args = append(args, "-logfile", r.RemoteLogfile)
	}
	return args
}

func (app *application) verbose() bool {
	return app.Verbose || app.VeryVerbose
}

// newApplication returns a new application ready to run.
func newApplication() *application {
	app := &application{
		RemoteListenTimeout: 1 * time.Minute,
	}
	app.serve.app = app
	return app
}

// Name implements command returning the binary name.
func (app *application) Name() string { return "gopls" }

// Usage implements command returning empty extra argument usage.
func (app *application) Usage() string { return "" }

// ShortHelp implements command returning the main binary help.
func (app *application) ShortHelp() string {
	return ""
}

// DetailedHelp implements command returning the main binary help.
// This includes the short help for all the sub commands.
func (app *application) DetailedHelp(f *flag.FlagSet) {
	w := tabwriter.NewWriter(f.Output(), 0, 0, 2, ' ', 0)
	defer w.Flush()

	fmt.Fprint(w, `
gopls is a Go language server.

It is typically used with an editor to provide language features. When no
command is specified, gopls will default to the 'serve' command. To see flags
for the 'serve' command, run 'gopls help serve'.

The language features can also be accessed via the gopls command-line interface.

For documentation of all its features, see:

   https://go.dev/gopls/features

Usage:
  gopls help [<subject>]

Command:
`)
	fmt.Fprint(w, "\nMain\t\n")
	for _, c := range app.mainCommands() {
		fmt.Fprintf(w, "  %s\t%s\n", c.Name(), c.ShortHelp())
	}
	fmt.Fprint(w, "\t\nFeatures\t\n")
	for _, c := range app.featureCommands() {
		fmt.Fprintf(w, "  %s\t%s\n", c.Name(), c.ShortHelp())
	}
	if app.verbose() {
		fmt.Fprint(w, "\t\nInternal Use Only\t\n")
		for _, c := range app.internalCommands() {
			fmt.Fprintf(w, "  %s\t%s\n", c.Name(), c.ShortHelp())
		}
	}
	if len(helpTopics) > 0 {
		fmt.Fprint(w, "\t\nAdditional help topics\t\n")
		for _, name := range slices.Sorted(maps.Keys(helpTopics)) {
			fmt.Fprintf(w, "  %s\t%s\n", name, helpTopics[name].short)
		}
	}
	fmt.Fprint(w, "\nflags:\n")
	printFlagDefaults(f)
	fmt.Fprint(w, "\nFor flags specific to running the language server (such as -listen, -logfile, or -debug), run 'gopls help serve'.\n")
}

// helpFlagValue is an optional extension to flag.Value that customizes a flag's
// type placeholder (for example, "-pos=span") and appends type syntax
// documentation to the flag's help message.
type helpFlagValue interface {
	flag.Value
	HelpType() string
	HelpString() string
}

// this is a slightly modified version of flag.PrintDefaults to give us control
func printFlagDefaults(s *flag.FlagSet) {
	var flags [][]*flag.Flag
	seen := map[flag.Value]int{}
	s.VisitAll(func(f *flag.Flag) {
		if i, ok := seen[f.Value]; !ok {
			seen[f.Value] = len(flags)
			flags = append(flags, []*flag.Flag{f})
		} else {
			flags[i] = append(flags[i], f)
		}
	})
	for _, entry := range flags {
		sort.SliceStable(entry, func(i, j int) bool {
			return len(entry[i].Name) < len(entry[j].Name)
		})
		var b strings.Builder
		for i, f := range entry {
			switch i {
			case 0:
				b.WriteString("  -")
			default:
				b.WriteString(",-")
			}
			b.WriteString(f.Name)
		}

		f := entry[0]
		name, usage := flag.UnquoteUsage(f)
		if hfv, ok := f.Value.(helpFlagValue); ok {
			if typ := hfv.HelpType(); typ != "" {
				name = typ
			}
			if extra := hfv.HelpString(); extra != "" {
				usage = strings.TrimSpace(usage)
				if usage != "" {
					// If the existing comment doesn't end on a punctuation,
					// add a period for separation between sentences.
					if strings.IndexByte(".!?:;", usage[len(usage)-1]) < 0 {
						usage += "."
					}
					usage += " " + extra
				} else {
					usage = extra
				}
			}
		}
		if len(name) > 0 {
			b.WriteString("=")
			b.WriteString(name)
		}
		// Boolean flags of one ASCII letter are so common we
		// treat them specially, putting their usage on the same line.
		if b.Len() <= 4 { // space, space, '-', 'x'.
			b.WriteString("\t")
		} else {
			// Four spaces before the tab triggers good alignment
			// for both 4- and 8-space tab stops.
			b.WriteString("\n    \t")
		}
		b.WriteString(strings.ReplaceAll(usage, "\n", "\n    \t"))
		if !isZeroValue(f, f.DefValue) {
			if reflect.TypeOf(f.Value).Elem().Name() == "stringValue" {
				fmt.Fprintf(&b, " (default %q)", f.DefValue)
			} else {
				fmt.Fprintf(&b, " (default %v)", f.DefValue)
			}
		}
		fmt.Fprint(s.Output(), b.String(), "\n")
	}
}

// isZeroValue is copied from the flags package
func isZeroValue(f *flag.Flag, value string) bool {
	// Build a zero value of the flag's Value type, and see if the
	// result of calling its String method equals the value passed in.
	// This works unless the Value type is itself an interface type.
	typ := reflect.TypeOf(f.Value)
	var z reflect.Value
	if typ.Kind() == reflect.Pointer {
		z = reflect.New(typ.Elem())
	} else {
		z = reflect.Zero(typ)
	}
	return value == z.Interface().(flag.Value).String()
}

// Run implements command, but should never be invoked directly.
// Main coordinates normalization and subcommand dispatching.
func (app *application) Run(ctx context.Context, args ...string) error {
	panic("unreachable: application.Run should never be called directly")
}

// Commands returns the set of commands supported by the gopls tool on the
// command line.
// The command is specified by the first non flag argument.
func (app *application) Commands() []command {
	var commands []command
	commands = append(commands, app.mainCommands()...)
	commands = append(commands, app.featureCommands()...)
	commands = append(commands, app.internalCommands()...)
	return commands
}

func (app *application) mainCommands() []command {
	return []command{
		&app.serve,
		&version{app: app},
		&help{app: app},
		&apiJSON{app: app},
		&licenses{app: app},
	}
}

func (app *application) internalCommands() []command {
	return []command{
		&vulncheck{app: app},
	}
}

func (app *application) featureCommands() []command {
	return []command{
		&callHierarchy{app: app},
		&check{app: app, Severity: "warning"},
		&codeaction{app: app},
		&codelens{app: app},
		&definition{app: app},
		&execute{app: app},
		&foldingRanges{app: app},
		&format{app: app},
		&headlessMCP{app: app},
		&highlight{app: app},
		&implementation{app: app},
		&imports{app: app},
		// Default Limit: 100 follows gopls/doc/design/gopls-cli.md (go.dev/cl/768861).
		&incomingCalls{CallFlags: CallFlags{app: app, Limit: 100}},
		&inspect{app: app},
		newRemote(app),
		&links{app: app},
		&lsp{app: app},
		&moveDecl{app: app},
		// Default Limit: 100 follows gopls/doc/design/gopls-cli.md (go.dev/cl/768861).
		&outgoingCalls{CallFlags: CallFlags{app: app, Limit: 100}},
		&prepareRename{app: app},
		&references{app: app},
		&rename{app: app},
		&semanticToken{app: app},
		&signature{app: app},
		&stats{app: app},
		&subTypes{TypeHierarchyFlags: TypeHierarchyFlags{app: app}},
		&superTypes{TypeHierarchyFlags: TypeHierarchyFlags{app: app}},
		&symbols{app: app},
		&workspaceSymbol{app: app},
	}
}

// connect creates and initializes a new in-process gopls LSP session.
func (app *application) connect(ctx context.Context) (*cli, *cache.Session, error) {
	root, err := os.Getwd()
	if err != nil {
		return nil, nil, fmt.Errorf("finding workdir: %v", err)
	}
	options := settings.DefaultOptions(app.options)
	if app.PrepareOptions != nil {
		app.PrepareOptions(options)
	}
	if app.VeryVerbose {
		options.VerboseOutput = true
	}
	params := initParams(root, options)
	if app.Remote != "" {
		// When connecting to a remote daemon, inject the client's local Go
		// environment into the initialize request. The daemon's workspace
		// environment defaults to the process environment in which the daemon
		// was started; sending the client's local environment ensures that
		// commands run with the client's GOARCH, GOOS, GOFLAGS, etc.
		if err := lsprpc.AddGoEnv(ctx, params); err != nil {
			return nil, nil, fmt.Errorf("reading Go environment: %w", err)
		}
		initOpts, ok := params.InitializationOptions.(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("unexpected type for InitializationOptions: %T", params.InitializationOptions)
		}
		if envVal, ok := initOpts["env"]; ok {
			envMap, ok := envVal.(map[string]any)
			if !ok {
				return nil, nil, fmt.Errorf(`unexpected type for InitializationOptions["env"]: %T`, envVal)
			}
			if options.Env == nil {
				options.Env = make(map[string]string, len(envMap))
			}
			for k, v := range envMap {
				options.Env[k] = fmt.Sprint(v)
			}
		}
	}
	client := newClient(app, options)
	var (
		svr      protocol.Server
		jsonConn jsonrpc2.Conn // non-nil when connected to a -remote daemon
		sess     *cache.Session
	)
	if app.Remote == "" {
		// local
		sess = cache.NewSession(ctx, cache.New(nil))
		svr = server.New(sess, client, options)
		ctx = protocol.WithClient(ctx, client)
	} else {
		// remote
		//
		// Passing remoteArgs allows an automatic address ("auto" or
		// "auto;<id>") to start the daemon if it is not already running,
		// configured by the -remote.* flags.
		netConn, err := lsprpc.ConnectToRemote(ctx, app.Remote, app.remoteArgs)
		if err != nil {
			return nil, nil, err
		}
		stream := jsonrpc2.NewHeaderStream(netConn)
		jsonConn = jsonrpc2.NewConn(stream)
		svr = protocol.ServerDispatcher(jsonConn)
		ctx = protocol.WithClient(ctx, client)

		// Handle incoming messages in the order the server sent them, unlike
		// protocol.Handlers, which handles each one in its own goroutine.
		//
		// The commands rely on this order: the server sends, for example, the
		// textDocument/publishDiagnostics notifications of a file before the
		// response to the gopls.diagnose_files command that produced them, and
		// 'gopls check' reads the diagnostics as soon as that response arrives.
		// (In the local case, the server calls the client directly, so the same
		// order holds.)
		//
		// TODO(hakim): implement pull-based diagnostics instead.
		//
		// This is safe only because the client has no direct access to the server.
		jsonConn.Go(ctx,
			jsonrpc2.MustReplyHandler(
				protocol.ClientHandler(client, jsonrpc2.MethodNotFound)))
	}
	cli, err := client.initialize(ctx, svr, params)
	if err != nil {
		return nil, nil, err
	}
	cli.conn = jsonConn
	cli.wd = root
	return cli, sess, nil
}

func initParams(rootDir string, opts *settings.Options) *protocol.ParamInitialize {
	if opts == nil {
		opts = settings.DefaultOptions()
	}
	params := &protocol.ParamInitialize{}
	params.RootURI = protocol.URIFromPath(rootDir)
	params.Capabilities.Workspace.Configuration = true

	// Identify ourselves to the server. Editors put their own name here, and
	// gopls uses it for telemetry; see recordClientInfo.
	//
	// The version matters only when the client and the server are distinct
	// binaries, which happens when -remote names an explicit address: the
	// address for -remote=auto is specific to the executable, so a daemon
	// reached that way always has the same version as its client.
	//
	// This name identifies the client; it must not be used to select server
	// behavior. See the comment in (*Snapshot).watchSubdirs for why keying
	// behavior on a client name is a mistake.
	params.ClientInfo = &protocol.ClientInfo{
		Name:    "gopls-cli",
		Version: versionpkg.Version(),
	}

	// If you add an additional option here,
	// you must update the map key of settings.DefaultOptions called in (*Application).connect.
	params.Capabilities.TextDocument.Hover = &protocol.HoverClientCapabilities{
		ContentFormat: []protocol.MarkupKind{opts.PreferredContentFormat},
	}
	// The symbols subcommand assumes hierarchical document symbol support,
	// and decodes only DocumentSymbol results; if this changes, update
	// symbols.Run to handle SymbolInformation too.
	params.Capabilities.TextDocument.DocumentSymbol.HierarchicalDocumentSymbolSupport = opts.HierarchicalDocumentSymbolSupport
	params.Capabilities.TextDocument.SemanticTokens = protocol.SemanticTokensClientCapabilities{}
	params.Capabilities.TextDocument.SemanticTokens.Formats = []protocol.TokenFormat{"relative"}
	params.Capabilities.TextDocument.SemanticTokens.Requests.Range = &protocol.Or_ClientSemanticTokensRequestOptions_range{Value: true}
	// params.Capabilities.TextDocument.SemanticTokens.Requests.Range.Value = true
	params.Capabilities.TextDocument.SemanticTokens.Requests.Full = &protocol.Or_ClientSemanticTokensRequestOptions_full{Value: true}
	params.Capabilities.TextDocument.SemanticTokens.TokenTypes = moreslices.ConvertStrings[string](semtok.Types)
	params.Capabilities.TextDocument.SemanticTokens.TokenModifiers = moreslices.ConvertStrings[string](semtok.Modifiers)
	params.Capabilities.TextDocument.CodeAction = protocol.CodeActionClientCapabilities{
		CodeActionLiteralSupport: protocol.ClientCodeActionLiteralOptions{
			CodeActionKind: protocol.ClientCodeActionKindOptions{
				ValueSet: []protocol.CodeActionKind{protocol.Empty}, // => all
			},
		},
	}
	params.Capabilities.Window.WorkDoneProgress = true
	params.Capabilities.Workspace.FileOperations = &protocol.FileOperationClientCapabilities{
		DidCreate: true,
	}
	params.InitializationOptions = goplsOptions(opts)
	return params
}

// initialize performs LSP's two-call client/server handshake.
func (client *client) initialize(ctx context.Context, server protocol.Server, params *protocol.ParamInitialize) (*cli, error) {
	result, err := server.Initialize(ctx, params)
	if err != nil {
		return nil, err
	}
	if err := server.Initialized(ctx, &protocol.InitializedParams{}); err != nil {
		return nil, err
	}
	client.initializeResult = result
	return &cli{client: client, server: server}, nil
}

// client implements [protocol.Client] and defines the LSP client
// operations of the gopls command.
//
// It holds the client-side state of a single client/server
// connection; it conceptually corresponds to a single call to
// connect(2).
type client struct {
	app     *application
	options *settings.Options

	initializeResult *protocol.InitializeResult // includes server capabilities

	progressMu sync.Mutex
	iwlToken   protocol.ProgressToken
	iwlDone    chan struct{}

	filesMu sync.Mutex // guards files map
	files   map[protocol.DocumentURI]*cmdFile
}

// cli handles the small amount of coordination the client and
// server share.
type cli struct {
	*client
	server protocol.Server
	conn   jsonrpc2.Conn // non-nil in -remote mode; used for raw RPC in lsp.go
	wd     string        // working directory captured at connect time
}

// cmdFile represents an open file in the gopls command LSP client.
type cmdFile struct {
	uri           protocol.DocumentURI
	mapper        *protocol.Mapper
	err           error
	diagnosticsMu sync.Mutex
	diagnostics   []protocol.Diagnostic
}

func newClient(app *application, options *settings.Options) *client {
	return &client{
		app:     app,
		options: options,
		files:   make(map[protocol.DocumentURI]*cmdFile),
		iwlDone: make(chan struct{}),
	}
}

func (cli *client) TextDocumentContentRefresh(context.Context, *protocol.TextDocumentContentRefreshParams) error {
	return nil
}

func (cli *client) CodeLensRefresh(context.Context) error { return nil }

func (cli *client) FoldingRangeRefresh(context.Context) error { return nil }

func (cli *client) LogTrace(context.Context, *protocol.LogTraceParams) error { return nil }

func (cli *client) ShowMessage(ctx context.Context, p *protocol.ShowMessageParams) error {
	fmt.Fprintf(os.Stderr, "%s: %s\n", p.Type, p.Message)
	return nil
}

func (cli *client) ShowMessageRequest(ctx context.Context, p *protocol.ShowMessageRequestParams) (*protocol.MessageActionItem, error) {
	return nil, nil
}

func (cli *client) LogMessage(ctx context.Context, p *protocol.LogMessageParams) error {
	// This logic causes server logging to be double-prefixed with a timestamp.
	//     2023/11/08 10:50:21 Error:2023/11/08 10:50:21 <actual message>
	// TODO(adonovan): print just p.Message, plus a newline if needed?
	switch p.Type {
	case protocol.Error:
		log.Print("Error:", p.Message)
	case protocol.Warning:
		log.Print("Warning:", p.Message)
	case protocol.Info:
		if cli.app.verbose() {
			log.Print("Info:", p.Message)
		}
	case protocol.Log:
		if cli.app.verbose() {
			log.Print("Log:", p.Message)
		}
	case protocol.Debug:
		if cli.app.verbose() {
			log.Print("Debug:", p.Message)
		}
	default:
		if cli.app.verbose() {
			log.Print(p.Message)
		}
	}
	return nil
}

func (cli *client) Event(ctx context.Context, t *any) error { return nil }

func (cli *client) RegisterCapability(ctx context.Context, p *protocol.RegistrationParams) error {
	return nil
}

func (cli *client) UnregisterCapability(ctx context.Context, p *protocol.UnregistrationParams) error {
	return nil
}

func (cli *client) WorkspaceFolders(ctx context.Context) ([]protocol.WorkspaceFolder, error) {
	return nil, nil
}

func (cli *client) Configuration(ctx context.Context, p *protocol.ParamConfiguration) ([]any, error) {
	results := make([]any, len(p.Items))
	for i, item := range p.Items {
		if item.Section != "gopls" {
			continue
		}
		results[i] = goplsOptions(cli.options)
	}
	return results, nil
}

// goplsOptions returns the configuration map for section "gopls" based on
// the client's options.
//
// TODO: investigate auto-generating this or adding json struct tags.
func goplsOptions(opts *settings.Options) map[string]any {
	// Preserve the historical CLI defaults for type-error analyzers.
	// (undeclaredname was replaced with a direct code action in v0.17.0
	// and is no longer a valid analyzer setting.)
	analyses := map[string]any{
		"fillreturns":    true,
		"nonewvars":      true,
		"noresultvalues": true,
	}
	m := map[string]any{
		"analyses": analyses,
	}
	if opts == nil {
		return m
	}
	if opts.VerboseOutput {
		m["verboseOutput"] = true
	}
	if opts.VerboseWorkDoneProgress {
		m["verboseWorkDoneProgress"] = true
	}
	if opts.SymbolMatcher != "" {
		m["symbolMatcher"] = string(opts.SymbolMatcher)
	}
	if opts.SymbolStyle != "" {
		m["symbolStyle"] = string(opts.SymbolStyle)
	}
	if opts.SymbolScope != "" {
		m["symbolScope"] = string(opts.SymbolScope)
	}
	if opts.SemanticTokens {
		m["semanticTokens"] = true
	}
	// User-configured analyses are merged into the non-nil default analyses
	// map initialized above, rather than replacing it (individual entries may
	// still override a default).
	for k, v := range opts.Analyses {
		analyses[k] = v
	}
	if len(opts.Codelenses) > 0 {
		lenses := make(map[string]any, len(opts.Codelenses))
		for k, v := range opts.Codelenses {
			lenses[string(k)] = v
		}
		m["codelenses"] = lenses
	}
	if len(opts.BuildFlags) > 0 {
		m["buildFlags"] = anySlice(opts.BuildFlags)
	}
	if len(opts.DirectoryFilters) > 0 {
		m["directoryFilters"] = anySlice(opts.DirectoryFilters)
	}
	if opts.HoverKind != "" {
		m["hoverKind"] = string(opts.HoverKind)
	}
	if opts.LinkTarget != "" {
		m["linkTarget"] = opts.LinkTarget
	}
	switch opts.LinksInHover {
	case settings.LinksInHover_None:
		m["linksInHover"] = false
	case settings.LinksInHover_LinkTarget:
		m["linksInHover"] = true
	case settings.LinksInHover_Gopls:
		m["linksInHover"] = "gopls"
	}
	if opts.Local != "" {
		m["local"] = opts.Local
	}
	if opts.Gofumpt {
		m["gofumpt"] = true
	}
	if opts.StaticcheckProvided {
		m["staticcheck"] = opts.Staticcheck
	}
	if len(opts.Hints) > 0 {
		hints := make(map[string]any, len(opts.Hints))
		for k, v := range opts.Hints {
			hints[string(k)] = v
		}
		m["hints"] = hints
	}
	if len(opts.Annotations) > 0 {
		annotations := make(map[string]any, len(opts.Annotations))
		for k, v := range opts.Annotations {
			annotations[string(k)] = v
		}
		m["annotations"] = annotations
	}
	if opts.Vulncheck != "" {
		m["vulncheck"] = string(opts.Vulncheck)
	}
	if opts.DiagnosticsDelay > 0 {
		m["diagnosticsDelay"] = opts.DiagnosticsDelay.String()
	}
	if opts.DiagnosticsTrigger != "" {
		m["diagnosticsTrigger"] = string(opts.DiagnosticsTrigger)
	}
	if opts.FileWatcher != "" {
		m["fileWatcher"] = string(opts.FileWatcher)
	}
	if len(opts.StandaloneTags) > 0 {
		m["standaloneTags"] = anySlice(opts.StandaloneTags)
	}
	if len(opts.TemplateExtensions) > 0 {
		m["templateExtensions"] = anySlice(opts.TemplateExtensions)
	}
	if opts.Matcher != "" {
		m["matcher"] = string(opts.Matcher)
	}
	if opts.ImportShortcut != "" {
		m["importShortcut"] = string(opts.ImportShortcut)
	}
	if opts.UsePlaceholders {
		m["usePlaceholders"] = true
	}
	if !opts.CompleteUnimported {
		m["completeUnimported"] = false
	}
	if !opts.DeepCompletion {
		m["deepCompletion"] = false
	}
	if !opts.CompleteFunctionCalls {
		m["completeFunctionCalls"] = false
	}
	if len(opts.Env) > 0 {
		env := make(map[string]any, len(opts.Env))
		for k, v := range opts.Env {
			env[k] = v
		}
		m["env"] = env
	}
	return m
}

func anySlice[T any](s []T) []any {
	res := make([]any, len(s))
	for i, v := range s {
		res[i] = v
	}
	return res
}

func (cli *client) ApplyEdit(ctx context.Context, p *protocol.ApplyWorkspaceEditParams) (*protocol.ApplyWorkspaceEditResult, error) {
	if f := cli.app.applyEdit; f != nil {
		return f(ctx, p)
	}
	if err := cli.applyWorkspaceEdit(&p.Edit); err != nil {
		return &protocol.ApplyWorkspaceEditResult{FailureReason: err.Error()}, nil
	}
	return &protocol.ApplyWorkspaceEditResult{Applied: true}, nil
}

// applyWorkspaceEdit applies a complete WorkspaceEdit to the client's
// files, honoring the preferred edit mode specified by cli.app.editMode.
// (Used by rename and by ApplyEdit downcalls.)
//
// See also:
//   - changedFiles in ../test/marker/marker_test.go for the golden-file capturing variant
//   - applyWorkspaceEdit in ../test/integration/fake/editor.go for the Editor variant
func (cli *client) applyWorkspaceEdit(wsedit *protocol.WorkspaceEdit) error {

	create := func(uri protocol.DocumentURI, content []byte) error {
		edits := []diff.Edit{{Start: 0, End: 0, New: string(content)}}
		return updateFile(uri.Path(), nil, content, edits, cli.app.editFlags)
	}

	delete := func(uri protocol.DocumentURI, content []byte) error {
		edits := []diff.Edit{{Start: 0, End: len(content), New: ""}}
		return updateFile(uri.Path(), content, nil, edits, cli.app.editFlags)
	}

	for _, c := range wsedit.DocumentChanges {
		switch {
		case c.TextDocumentEdit != nil:
			f := cli.getFile(c.TextDocumentEdit.TextDocument.URI)
			if f.err != nil {
				return f.err
			}
			// TODO(adonovan): sanity-check c.TextDocumentEdit.TextDocument.Version
			edits := protocol.AsTextEdits(c.TextDocumentEdit.Edits)
			if err := applyTextEdits(f.mapper, edits, cli.app.editFlags); err != nil {
				return err
			}

		case c.CreateFile != nil:
			if err := create(c.CreateFile.URI, []byte{}); err != nil {
				return err
			}

		case c.RenameFile != nil:
			// Analyze as creation + deletion. (NB: loses file mode.)
			f := cli.getFile(c.RenameFile.OldURI)
			if f.err != nil {
				return f.err
			}
			if err := create(c.RenameFile.NewURI, f.mapper.Content); err != nil {
				return err
			}
			if err := delete(f.mapper.URI, f.mapper.Content); err != nil {
				return err
			}

		case c.DeleteFile != nil:
			f := cli.getFile(c.DeleteFile.URI)
			if f.err != nil {
				return f.err
			}
			if err := delete(f.mapper.URI, f.mapper.Content); err != nil {
				return err
			}

		default:
			return fmt.Errorf("unknown DocumentChange: %#v", c)
		}
	}
	return nil
}

// applyTextEdits applies a list of edits to the mapper file content,
// using the preferred edit mode. It is a no-op if there are no edits.
func applyTextEdits(mapper *protocol.Mapper, edits []protocol.TextEdit, flags *EditFlags) error {
	if len(edits) == 0 {
		return nil
	}
	newContent, diffEdits, err := protocol.ApplyEdits(mapper, edits)
	if err != nil {
		return err
	}
	return updateFile(mapper.URI.Path(), mapper.Content, newContent, diffEdits, flags)
}

// updateFile performs a content update operation on the specified file.
// If the old content is nil, the operation creates the file.
// If the new content is nil, the operation deletes the file.
// The flags control whether the operation is written, or merely listed, diffed, or printed.
func updateFile(filename string, old, new []byte, edits []diff.Edit, flags *EditFlags) error {
	if flags.List {
		fmt.Println(filename)
	}

	if flags.Write {
		if flags.Preserve && old != nil { // edit or delete
			if err := os.WriteFile(filename+".orig", old, 0666); err != nil {
				return err
			}
		}

		if new != nil {
			// create or edit
			if old == nil {
				// Create the file, first creating the file's directory if it does not exist (e.g. a
				// new package created by move_decl).
				// TODO(mkalil): investigate how this affects the "rename" cli
				// command, specifically for package renames that result in
				// renaming directories.
				if err := os.MkdirAll(filepath.Dir(filename), 0777); err != nil {
					return err
				}
			}
			if err := os.WriteFile(filename, new, 0666); err != nil {
				return err
			}
		} else {
			// delete
			if err := os.Remove(filename); err != nil {
				return err
			}
		}
	}

	if flags.Diff {
		// For diffing, creations and deletions are equivalent
		// updating an empty file and making an existing file empty.
		unified, err := diff.ToUnified(filename+".orig", filename, string(old), edits, diff.DefaultContextLines)
		if err != nil {
			return err
		}
		fmt.Print(unified)
	}

	// No flags: just print edited file content.
	//
	// This makes no sense for multiple files.
	// (We should probably change the default to -diff.)
	if !(flags.List || flags.Write || flags.Diff) {
		os.Stdout.Write(new)
	}

	return nil
}

func (cli *client) PublishDiagnostics(ctx context.Context, p *protocol.PublishDiagnosticsParams) error {
	// Don't worry about diagnostics without versions.
	//
	// (Note: the representation of PublishDiagnosticsParams
	// cannot distinguish a missing Version from v0, but the
	// server never sends back an explicit zero.)
	if p.Version == 0 {
		return nil
	}

	file := cli.getFile(p.URI)

	file.diagnosticsMu.Lock()
	defer file.diagnosticsMu.Unlock()

	file.diagnostics = append(file.diagnostics, p.Diagnostics...)

	// Perform a crude in-place deduplication.
	// TODO(golang/go#60122): replace the gopls.diagnose_files
	// command with support for textDocument/diagnostic,
	// so that we don't need to do this de-duplication.
	type key [6]any
	seen := make(set.Set[key])
	out := file.diagnostics[:0]
	for _, d := range file.diagnostics {
		var codeHref string
		if desc := d.CodeDescription; desc != nil {
			codeHref = desc.Href
		}
		k := key{d.Range, d.Severity, d.Code, codeHref, d.Source, d.MessageString()}
		if seen.Insert(k) {
			out = append(out, d)
		}
	}
	file.diagnostics = out

	return nil
}

func (cli *client) Progress(_ context.Context, params *protocol.ProgressParams) error {
	if _, ok := params.Token.(string); !ok {
		return fmt.Errorf("unexpected progress token: %[1]T %[1]v", params.Token)
	}

	switch v := params.Value.(type) {
	case *protocol.WorkDoneProgressBegin:
		if v.Title == server.DiagnosticWorkTitle(server.FromInitialWorkspaceLoad) {
			cli.progressMu.Lock()
			cli.iwlToken = params.Token
			cli.progressMu.Unlock()
		}

	case *protocol.WorkDoneProgressReport:
		if cli.app.Verbose {
			fmt.Fprintln(os.Stderr, v.Message)
		}

	case *protocol.WorkDoneProgressEnd:
		cli.progressMu.Lock()
		iwlToken := cli.iwlToken
		cli.progressMu.Unlock()

		if params.Token == iwlToken {
			close(cli.iwlDone)
		}
	}
	return nil
}

func (cli *client) ShowDocument(ctx context.Context, params *protocol.ShowDocumentParams) (*protocol.ShowDocumentResult, error) {
	var success bool
	if params.External {
		// Open URI in external browser.
		success = browser.Open(params.URI)
	} else {
		// Open file in editor, optionally taking focus and selecting a range.
		// (client has no editor. Should it fork+exec $EDITOR?)
		log.Printf("Server requested that client editor open %q (takeFocus=%t, selection=%+v)",
			params.URI, params.TakeFocus, params.Selection)
		success = true
	}
	return &protocol.ShowDocumentResult{Success: success}, nil
}

func (cli *client) WorkDoneProgressCreate(context.Context, *protocol.WorkDoneProgressCreateParams) error {
	return nil
}

func (cli *client) DiagnosticRefresh(context.Context) error {
	return nil
}

func (cli *client) InlayHintRefresh(context.Context) error {
	return nil
}

func (cli *client) SemanticTokensRefresh(context.Context) error {
	return nil
}

func (cli *client) InlineValueRefresh(context.Context) error {
	return nil
}

// getFile returns the specified file, adding it to the client state if needed.
func (cli *client) getFile(uri protocol.DocumentURI) *cmdFile {
	cli.filesMu.Lock()
	defer cli.filesMu.Unlock()

	file, found := cli.files[uri]
	if !found || file.err != nil {
		file = &cmdFile{
			uri: uri,
		}
		cli.files[uri] = file
	}
	if file.mapper == nil {
		content, err := os.ReadFile(uri.Path())
		if err != nil {
			file.err = fmt.Errorf("getFile: %v: %v", uri, err)
			return file
		}
		file.mapper = protocol.NewMapper(uri, content)
	}
	return file
}

// openFile returns the specified file, adding it to the client state
// if needed, and notifying the server that it was opened. This method
// in on `cli` instead of `client`, as it needs to call the server on
// newly opened files.
func (cli *cli) openFile(ctx context.Context, uri protocol.DocumentURI) (*cmdFile, error) {
	file := cli.getFile(uri)
	if file.err != nil {
		return nil, file.err
	}

	// Choose language ID from file extension.
	var langID protocol.LanguageKind // "" eventually maps to file.UnknownKind
	switch filepath.Ext(uri.Path()) {
	case ".go":
		langID = "go"
	case ".mod":
		langID = "go.mod"
	case ".sum":
		langID = "go.sum"
	case ".work":
		langID = "go.work"
	case ".s":
		langID = "go.s"
	}

	p := &protocol.DidOpenTextDocumentParams{
		TextDocument: protocol.TextDocumentItem{
			URI:        uri,
			LanguageID: langID,
			Version:    1,
			Text:       string(file.mapper.Content),
		},
	}
	if err := cli.server.DidOpen(ctx, p); err != nil {
		// TODO(adonovan): is this assignment concurrency safe?
		file.err = fmt.Errorf("%v: %v", uri, err)
		return nil, file.err
	}
	return file, nil
}

func diagnoseFiles(ctx context.Context, server protocol.Server, files []protocol.DocumentURI) error {
	cmd := protocolcommand.NewDiagnoseFilesCommand("Diagnose files", protocolcommand.DiagnoseFilesArgs{
		Files: files,
	})
	return executeCommand(ctx, server, cmd)
}

func (cli *cli) terminate(ctx context.Context) {
	if err := cli.server.Shutdown(ctx); err != nil {
		log.Printf("server shutdown failed: %v", err)
	}

	// Don't call Exit as it terminates the server process,
	// which is the same as this client process.
	// c.server.Exit(ctx)
}

// Implement io.Closer.
func (cli *client) Close() error {
	return nil
}

// -- conversions to span (UTF-8) domain --

// locationSpan converts a protocol (UTF-16) Location to a (UTF-8) span.
// Precondition: the URIs of Location and Mapper match.
func (f *cmdFile) locationSpan(loc protocol.Location) (span, error) {
	// TODO(adonovan): check that l.URI matches m.URI.
	return f.rangeSpan(loc.Range)
}

// rangeSpan converts a protocol (UTF-16) range to a (UTF-8) span.
// The resulting span has valid Positions and Offsets.
func (f *cmdFile) rangeSpan(r protocol.Range) (span, error) {
	start, end, err := f.mapper.RangeOffsets(r)
	if err != nil {
		return span{}, err
	}
	return f.offsetSpan(start, end)
}

// offsetSpan converts a byte-offset interval to a (UTF-8) span.
// The resulting span contains line, column, and offset information.
func (f *cmdFile) offsetSpan(start, end int) (span, error) {
	if start > end {
		return span{}, fmt.Errorf("start offset (%d) > end (%d)", start, end)
	}
	startPoint, err := offsetPoint(f.mapper, start)
	if err != nil {
		return span{}, fmt.Errorf("start: %v", err)
	}
	endPoint, err := offsetPoint(f.mapper, end)
	if err != nil {
		return span{}, fmt.Errorf("end: %v", err)
	}
	return newSpan(f.mapper.URI, startPoint, endPoint), nil
}

// offsetPoint converts a byte offset to a span (UTF-8) point.
// The resulting point contains line, column, and offset information.
func offsetPoint(m *protocol.Mapper, offset int) (point, error) {
	if !(0 <= offset && offset <= len(m.Content)) {
		return point{}, fmt.Errorf("invalid offset %d (want 0-%d)", offset, len(m.Content))
	}
	line, col8 := m.OffsetLineCol8(offset)
	return newPoint(line, col8, offset), nil
}

// -- conversions from span (UTF-8) domain --

// spanLocation converts a (UTF-8) span to a protocol (UTF-16) range.
// Precondition: the URIs of spanLocation and Mapper match.
func (f *cmdFile) spanLocation(s span) (protocol.Location, error) {
	rng, err := f.spanRange(s)
	if err != nil {
		return protocol.Location{}, err
	}
	return f.mapper.URI.Location(rng), nil
}

// spanRange converts a (UTF-8) span to a protocol (UTF-16) range.
// Precondition: the URIs of span and Mapper match.
func (f *cmdFile) spanRange(s span) (protocol.Range, error) {
	// Assert that we aren't using the wrong mapper.
	// We check only the base name, and case insensitively,
	// because we can't assume clean paths, no symbolic links,
	// case-sensitive directories. The authoritative answer
	// requires querying the file system, and we don't want
	// to do that.
	if !strings.EqualFold(f.mapper.URI.Base(), s.URI().Base()) {
		return protocol.Range{}, bug.Errorf("mapper is for file %q instead of %q", f.mapper.URI, s.URI())
	}
	if !s.HasPosition() && !s.HasOffset() {
		return protocol.Range{}, nil
	}
	start, err := pointPosition(f.mapper, s.Start())
	if err != nil {
		return protocol.Range{}, fmt.Errorf("start: %w", err)
	}
	end, err := pointPosition(f.mapper, s.End())
	if err != nil {
		return protocol.Range{}, fmt.Errorf("end: %w", err)
	}
	return protocol.Range{Start: start, End: end}, nil
}

// pointPosition converts a valid span (UTF-8) point to a protocol (UTF-16) position.
func pointPosition(m *protocol.Mapper, p point) (protocol.Position, error) {
	if p.HasPosition() {
		return m.LineCol8Position(p.Line(), p.Column())
	}
	if p.HasOffset() {
		return m.OffsetPosition(p.Offset())
	}
	return protocol.Position{}, fmt.Errorf("point has neither offset nor line/column")
}
