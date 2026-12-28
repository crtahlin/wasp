// Copyright 2026 The Wasp Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package transaction_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// allowedNoSyncCallers lists every non-test file under pkg and cmd that
// calls CommitNoSync or takes it as a method value, with the number of
// uses. A commit made with CommitNoSync can be lost to a
// killed process, so each new caller needs a deliberate decision that losing
// it is harmless (wasp #1046, spec "Design after the bench gate"), and a
// change to this list.
var allowedNoSyncCallers = map[string]int{
	// The access-order update of a cached chunk, and adding a chunk to
	// the cache.
	"pkg/storer/internal/cache/cache.go": 2,
	// The chunk puts of an upload session; its Done stays synced.
	"pkg/storer/uploadstore.go": 1,
	// transaction.CommitNoSync asks the batch.
	"pkg/storer/internal/transaction/transaction.go": 1,
}

var noSyncCall = regexp.MustCompile(`\.CommitNoSync\b`)

func TestCommitNoSyncCallers(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}

	found := make(map[string]int)
	for _, dir := range []string{"pkg", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return nil
			}
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if n := len(noSyncCall.FindAll(b, -1)); n > 0 {
				rel, err := filepath.Rel(root, path)
				if err != nil {
					return err
				}
				found[filepath.ToSlash(rel)] = n
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for file, n := range found {
		if want, ok := allowedNoSyncCallers[file]; !ok {
			t.Errorf("%s calls CommitNoSync %d times and is not in the allowed list", file, n)
		} else if n != want {
			t.Errorf("%s calls CommitNoSync %d times, the allowed list says %d", file, n, want)
		}
	}
	for file, want := range allowedNoSyncCallers {
		if _, ok := found[file]; !ok {
			t.Errorf("%s is in the allowed list with %d calls but calls CommitNoSync none", file, want)
		}
	}
}
