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

// A commit made with CommitNoSync can be lost to a killed process, so each
// new use needs a deliberate decision that losing it is harmless (wasp
// #1046, spec "Design after the bench gate"), and a change to these lists.
// They count, per non-test file under pkg and cmd, the uses of CommitNoSync
// (calls and method values) and the calls of the storer's runNoSync helper,
// which ends a transaction with CommitNoSync.
var allowedNoSyncUses = map[string]map[string]int{
	"CommitNoSync": {
		// The access-order update of a cached chunk, and adding a chunk
		// to the cache.
		"pkg/storer/internal/cache/cache.go": 2,
		// runNoSync.
		"pkg/storer/uploadstore.go": 1,
		// transaction.CommitNoSync asks the batch.
		"pkg/storer/internal/transaction/transaction.go": 1,
	},
	"runNoSync": {
		// The chunk puts of an upload session, upload store and pin
		// store; its Done stays synced.
		"pkg/storer/uploadstore.go": 2,
	},
}

var noSyncPatterns = map[string]*regexp.Regexp{
	"CommitNoSync": regexp.MustCompile(`\.CommitNoSync\b`),
	// A call, not the definition.
	"runNoSync": regexp.MustCompile(`(?m)(^|[^\w])runNoSync\(`),
}

var runNoSyncDefinition = regexp.MustCompile(`func runNoSync\(`)

func TestCommitNoSyncCallers(t *testing.T) {
	t.Parallel()

	root, err := filepath.Abs(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("module root not found at %s: %v", root, err)
	}

	found := map[string]map[string]int{"CommitNoSync": {}, "runNoSync": {}}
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
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			for name, re := range noSyncPatterns {
				n := len(re.FindAll(b, -1))
				if name == "runNoSync" {
					n -= len(runNoSyncDefinition.FindAll(b, -1))
				}
				if n > 0 {
					found[name][rel] = n
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	for name, allowed := range allowedNoSyncUses {
		for file, n := range found[name] {
			if want, ok := allowed[file]; !ok {
				t.Errorf("%s uses %s %d times and is not in the allowed list", file, name, n)
			} else if n != want {
				t.Errorf("%s uses %s %d times, the allowed list says %d", file, name, n, want)
			}
		}
		for file, want := range allowed {
			if _, ok := found[name][file]; !ok {
				t.Errorf("%s is in the allowed list with %d uses of %s but has none", file, want, name)
			}
		}
	}
}
