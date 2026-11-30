package collector

import (
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	iv := 2 * time.Second
	want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second, time.Minute, time.Minute}
	for i, w := range want {
		if got := backoff(iv, i+1); got != w {
			t.Fatalf("failures=%d: got %v, want %v", i+1, got, w)
		}
	}
}
