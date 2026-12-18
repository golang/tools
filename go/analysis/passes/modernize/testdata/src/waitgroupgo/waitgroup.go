package waitgroup

import (
	"fmt"
	"sync"
)

// supported case for pattern 1.
func _() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer wg.Done()
		fmt.Println()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer wg.Done()
	}()

	for range 10 {
		wg.Add(1)
		go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
			defer wg.Done()
			fmt.Println()
		}()
	}
}

// supported case for pattern 2.
func _() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		wg.Done()
	}()

	for range 10 {
		wg.Add(1)
		go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
			fmt.Println()
			wg.Done()
		}()
	}

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer func() {
			println("cleanup")
		}()
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer func() {
			recover := func() {}
			recover()
		}()
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer func() {
			func() {
				recover()
			}()
		}()
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		func() {
			defer cleanup()
		}()
		fmt.Println()
		wg.Done()
	}()
}

// this function puts some wrong usages, for which waitgroupgo modernizer offers no fixes.
func _() {
	var wg sync.WaitGroup
	wg.Add(1) // noop: the body calls Done again.
	go func() {
		defer wg.Done()
		defer wg.Done()
		fmt.Println()
	}()

	wg.Add(1) // noop: the body calls Done again.
	go func() {
		defer wg.Done()
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1) // noop: the body calls Done again.
	go func() {
		fmt.Println()
		wg.Done()
		wg.Done()
	}()
}

// this function puts the unsupported cases of pattern 1.
func _() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {}()

	wg.Add(1)
	go func(i int) {
		defer wg.Done()
		fmt.Println(i)
	}(1)

	wg.Add(1)
	go func() {
		fmt.Println()
		defer wg.Done()
	}()

	wg.Add(1)
	go func() { // noop: no wg.Done call inside function body.
		fmt.Println()
	}()

	go func() { // noop: no Add call before this go stmt.
		defer wg.Done()
		fmt.Println()
	}()

	wg.Add(2) // noop: only support Add(1).
	go func() {
		defer wg.Done()
	}()

	var wg1 sync.WaitGroup
	wg1.Add(1) // noop: Add and Done should be the same object.
	go func() {
		defer wg.Done()
		fmt.Println()
	}()

	wg.Add(1) // noop: Add and Done should be the same object.
	go func() {
		defer wg1.Done()
		fmt.Println()
	}()

	wg.Add(1) // noop: function literal has return values, wg.Go requires func().
	go func() int {
		defer wg.Done()
		return 0
	}()
}

// this function puts the unsupported cases of pattern 2.
func _() {
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		wg.Done()
		fmt.Println()
	}()

	go func() { // noop: no Add call before this go stmt.
		fmt.Println()
		wg.Done()
	}()

	var wg1 sync.WaitGroup
	wg1.Add(1) // noop: Add and Done should be the same object.
	go func() {
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1) // noop: Add and Done should be the same object.
	go func() {
		fmt.Println()
		wg1.Done()
	}()

	wg.Add(1) // noop: function literal has return values, wg.Go requires func().
	go func() int {
		fmt.Println()
		wg.Done()
		return 0
	}()

	wg.Add(1) // noop: deferred recover changes panic/Done semantics.
	go func() {
		defer func() {
			recover()
		}()
		panic("x")
		wg.Done()
	}()

	wg.Add(1) // noop: named-function defer may recover.
	go func() {
		defer cleanup()
		fmt.Println()
		wg.Done()
	}()

	wg.Add(1) // noop: Done is called on a variable that shadows wg (go.dev/issue/82875).
	go func() {
		wg := &wg1
		wg.Done()
	}()

	var s Server
	s.wg.Add(1) // noop: Done is called on a variable that shadows s (go.dev/issue/82875).
	go func() {
		s := Server{}
		s.wg.Done()
	}()
}

// Cases where there is an early return inside the function literal.
func _(skip bool) {
	var wg sync.WaitGroup
	wg.Add(1) // noop: the trailing Done is skipped by an early return.
	go func() {
		if skip {
			return
		}
		wg.Done()
	}()

	wg.Add(1) // noop: WaitGroup.Go would call Done a second time after the early Done.
	go func() {
		if skip {
			wg.Done()
			return
		}
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		f := func() {
			return
		}
		f()
		wg.Done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer wg.Done()
		if skip {
			return
		}
	}()
}

// Cases where the goroutine body uses the WaitGroup outside the pattern.
func _() {
	var wg sync.WaitGroup
	wg.Add(1) // noop: the body passes wg to another function.
	go func() {
		defer wg.Done()
		useWaitGroup(&wg)
	}()

	wg.Add(1) // noop: a nested function uses wg.
	go func() {
		defer wg.Done()
		done := func() { wg.Done() }
		done()
	}()

	wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		defer wg.Done()
		{
			var wg sync.WaitGroup
			wg.Wait()
		}
	}()
}

func useWaitGroup(*sync.WaitGroup) {}

func cleanup() {}

type Server struct {
	wg sync.WaitGroup
}

type ServerContainer struct {
	serv Server
}

func _() {
	var s Server
	s.wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		print()
		s.wg.Done()
	}()

	var sc ServerContainer
	sc.serv.wg.Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		print()
		sc.serv.wg.Done()
	}()

	var wg sync.WaitGroup
	arr := [1]*sync.WaitGroup{&wg}
	arr[0].Add(1)
	go func() { // want "Goroutine creation can be simplified using WaitGroup.Go"
		print()
		arr[0].Done()
	}()
}
