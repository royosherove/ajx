package util

import "sync"

// The folders that can hold a copy of the person's sign-in right now, for an
// end of the process that waits for nothing (`ajx ci --timeout-grace`).
var signInRoots = struct {
	mu    sync.Mutex
	paths map[string]int
}{paths: map[string]int{}}

// HoldsSignIn notes such a folder until the returned function is called.
func HoldsSignIn(path string) (gone func()) {
	if path == "" {
		return func() {}
	}
	signInRoots.mu.Lock()
	defer signInRoots.mu.Unlock()
	signInRoots.paths[path]++
	return sync.OnceFunc(func() {
		signInRoots.mu.Lock()
		defer signInRoots.mu.Unlock()
		if signInRoots.paths[path]--; signInRoots.paths[path] <= 0 {
			delete(signInRoots.paths, path)
		}
	})
}

// SignInRoots returns the folders noted now.
func SignInRoots() []string {
	signInRoots.mu.Lock()
	defer signInRoots.mu.Unlock()
	var found []string
	for path := range signInRoots.paths {
		found = append(found, path)
	}
	return found
}
