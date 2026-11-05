package waitgroup

import "sync"

// Calls in receivers must not be removed, for either form of Done.
func receiverCall(group func() *sync.WaitGroup) {
	group().Add(1)
	go func() {
		defer group().Done()
	}()

	group().Add(1)
	go func() {
		group().Done()
	}()
}

// Calls nested in selectors also have effects.
func receiverSelector(server func() *Server) {
	server().wg.Add(1)
	go func() {
		defer server().wg.Done()
	}()
}

// Rewriting either form would remove a channel receive.
func receiverReceive(groups <-chan *sync.WaitGroup) {
	(<-groups).Add(1)
	go func() {
		defer (<-groups).Done()
	}()

	(<-groups).Add(1)
	go func() {
		(<-groups).Done()
	}()
}

// A pure built-in call in the receiver does not prevent rewriting.
func receiverPureBuiltin(groups []*sync.WaitGroup) {
	groups[len(groups)-1].Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer groups[len(groups)-1].Done()
	}()
}
