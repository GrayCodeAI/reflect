package session

import "testing"

// Whether the user chose the model decides if a session keeps it, so every
// way to store or copy a session has to remember it.
func TestModelChosenIsStoredAndCopied(t *testing.T) {
	for _, backend := range []string{"jsonl", "sqlite", generationMode} {
		t.Run(backend, func(t *testing.T) {
			setTestSessionsDir(t, t.TempDir())
			t.Setenv("REFLECT_SESSION_BACKEND", backend)
			for id, chosen := range map[string]bool{"chosen": true, "followed": false} {
				s := &Session{
					ID: id, Provider: "local", Model: "coder", ModelChosen: chosen, CWD: t.TempDir(),
					Messages: []Message{{Role: "user", Content: "hi"}, {Role: "assistant", Content: "hello"}},
				}
				if err := Save(s); err != nil {
					t.Fatal(err)
				}
				loaded, err := Load(id)
				if err != nil || loaded.ModelChosen != chosen || loaded.Model != "coder" {
					t.Fatalf("%s: loaded %+v, %v", id, loaded, err)
				}
				fork, err := Fork(id, 1)
				if err != nil || fork.ModelChosen != chosen {
					t.Fatalf("%s: forked %+v, %v", id, fork, err)
				}
				opened, lock, err := OpenForkSnapshotAs(loaded, id+"-copy")
				if err != nil || opened.ModelChosen != chosen {
					t.Fatalf("%s: opened a copy %+v, %v", id, opened, err)
				}
				lock.Release()
			}
		})
	}
}
