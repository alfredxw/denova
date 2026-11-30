//go:build unix

package hostruntime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCaptureBoundsInheritedPipes(t *testing.T) {
	for _, ending := range []string{"wait", "exit 0"} {
		t.Run(ending, func(t *testing.T) {
			home := t.TempDir()
			shell := filepath.Join(home, "shell")
			if err := os.WriteFile(shell, []byte("#!/bin/sh\nsleep 4 &\n"+ending+"\n"), 0700); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			start := time.Now()
			_, err := capture(ctx, shell, home, os.Environ())
			if err == nil || time.Since(start) > 2*time.Second {
				t.Fatalf("capture returned after %v with error %v", time.Since(start), err)
			}
		})
	}
}
