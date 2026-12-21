package a

import "sync"

func f() {
	var wg sync.WaitGroup
	wg.Add(1) // ok
	go func() {
		wg.Add(1) // want "WaitGroup.Add called from inside new goroutine"
		// ...
		wg.Add(1) // ok
	}()
	wg.Add(1) // ok
}

func g() {
	var wg sync.WaitGroup
	go run(func() {
		wg.Add(1) // ok: the literal is an argument of the call, not its callee
	})
}

func run(f func()) { f() }
