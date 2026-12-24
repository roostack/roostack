package parked

import (
	"os/exec"
	"sync"
	"testing"
	"time"
)

// Releasing the claim on a service lets it go at once, also while Roostack
// is starting programs, which hold its open files until they run.
func TestLockReleased(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
					exec.Command("true").Run()
				}
			}
		})
	}
	defer wg.Wait()
	defer close(stop)
	for end := time.Now().Add(500 * time.Millisecond); time.Now().Before(end); {
		release, err := s.Lock("immich")
		if err != nil {
			t.Fatalf("after it was released: %v", err)
		}
		if _, err := s.Lock("immich"); err == nil {
			t.Fatal("claimed twice")
		}
		release()
	}
}
