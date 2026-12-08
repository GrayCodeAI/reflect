package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/GrayCodeAI/reflect/internal/eventlog"
	"github.com/GrayCodeAI/reflect/internal/eventlog/zstdz"
)

func TestGenerationForkSharesOnlyTheSavedPrefix(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	parent := &Session{ID: "parent", WorkMode: "review", Agent: "reviewer"}
	for i := 1; i <= 75; i++ {
		msg := Message{Role: "user", Content: fmt.Sprintf("message-%d-", i) + strings.Repeat("sample ", 200)}
		parent.Messages = append(parent.Messages, msg)
		parent.Events = append(parent.Events, eventlog.WireEvent{Type: eventlog.UserMessage, Seq: uint64(i), Data: mustJSON(t, msg)})
	}
	if err := SaveWithZstd(parent); err != nil {
		t.Fatal(err)
	}
	oldManifest := filepath.Join(generationDir(sessionsDir(), parent.ID), generationName(1, 1))
	before, err := os.ReadFile(oldManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ForkAtEvent(parent.ID, 76); err == nil {
		t.Fatal("accepted an event boundary past the durable head")
	}
	first, err := Fork(parent.ID, 39)
	if err != nil {
		t.Fatal(err)
	}
	second, err := ForkAtEvent(parent.ID, 40)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(oldManifest)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("fork rewrote parent manifest: %v", err)
	}
	for _, child := range []*Session{first, second} {
		entries, err := os.ReadDir(child.generationChunksDir)
		if err != nil {
			t.Fatal(err)
		}
		shared := 0
		for _, entry := range entries {
			p, err := os.Stat(filepath.Join(parent.generationChunksDir, entry.Name()))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			c, err := entry.Info()
			if err != nil {
				t.Fatal(err)
			}
			if os.SameFile(p, c) {
				shared++
			}
		}
		if shared < 4 {
			t.Fatalf("fork of 40 messages/events shared only %d complete chunks", shared)
		}
		got, err := Load(child.ID)
		if err != nil || len(got.Messages) != 40 || strings.Contains(got.Messages[39].Content, "message-41-") ||
			got.Agent != "reviewer" || got.WorkMode != "review" || got.Events[39].Seq != 40 {
			t.Fatalf("fork projection: %+v (%v)", got, err)
		}
	}
	if len(second.Events) != 41 || second.Events[40].Type != eventlog.SessionEndSeed {
		t.Fatal("event fork lost private seed boundary")
	}
	oldParts := first.generationChunksDir
	first.Messages[39].Content = "child-only edit"
	if err := Save(first); err != nil {
		t.Fatal(err)
	}
	parent.Name = "renamed by the owner"
	parent.Messages[0].Content = "parent-only edit"
	if err := Save(parent); err != nil {
		t.Fatal(err)
	}
	if err := Delete(parent.ID); err != nil {
		t.Fatal(err)
	}
	// Move and collect the parent's whole artifact tree, including every
	// generation and chunk name. No child path may resolve through it.
	archived := filepath.Join(t.TempDir(), "archived-parent")
	if err := os.Rename(generationDir(sessionsDir(), parent.ID), archived); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(archived); err != nil {
		t.Fatal(err)
	}
	// Also collect the first child's old revision before reloading its newest.
	if err := os.Remove(filepath.Join(generationDir(sessionsDir(), first.ID), generationName(1, 1))); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(oldParts); err != nil {
		t.Fatal(err)
	}
	firstRead, err := Load(first.ID)
	if err != nil || len(firstRead.Messages) != 40 || firstRead.Messages[39].Content != "child-only edit" ||
		!strings.HasPrefix(firstRead.Messages[0].Content, "message-1-") {
		t.Fatalf("independent child: %+v %v", firstRead, err)
	}
	secondRead, err := Load(second.ID)
	if err != nil || !strings.HasPrefix(secondRead.Messages[39].Content, "message-40-") {
		t.Fatalf("sibling changed after collection: %+v %v", secondRead, err)
	}
}

func TestGenerationForkReadsInlinePredecessors(t *testing.T) {
	t.Setenv("REFLECT_STATE_DIR", t.TempDir())
	t.Setenv("REFLECT_SESSION_BACKEND", generationMode)
	for _, codec := range []string{"json", "zstd"} {
		root := generationDir(sessionsDir(), codec)
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
		old := &Session{ID: codec, Messages: []Message{{Role: "user", Content: "from old writer"}, {Role: "assistant", Content: "excluded"}}}
		body, err := json.Marshal(old)
		if err != nil {
			t.Fatal(err)
		}
		if codec == "zstd" {
			frame, err := zstdz.CompressFrame(body)
			if err != nil {
				t.Fatal(err)
			}
			body, err = json.Marshal(frame)
			if err != nil {
				t.Fatal(err)
			}
		}
		h, err := json.Marshal(generationHeader{Version: 1, ID: codec, Number: 1, Codec: codec, Digest: fmt.Sprintf("%x", sha256.Sum256(body))})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, generationName(1, 1)), bytes.Join([][]byte{h, body, nil}, []byte{'\n'}), 0o600); err != nil {
			t.Fatal(err)
		}
		child, err := Fork(codec, 0)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		got, err := Load(child.ID)
		if err != nil || len(got.Messages) != 1 || got.Messages[0].Content != "from old writer" {
			t.Fatalf("inline %s fork: %+v %v", codec, got, err)
		}
		entries, err := os.ReadDir(got.generationChunksDir)
		if err != nil || len(entries) != 1 {
			t.Fatalf("child chunks: %v %v", entries, err)
		}
		part := filepath.Join(got.generationChunksDir, entries[0].Name())
		if err := os.WriteFile(part, []byte("damaged"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Load(child.ID); err == nil {
			t.Fatal("opened a fork with corrupted history")
		}
		if err := Save(got); err == nil {
			t.Fatal("overwrote a corrupted generation")
		}
	}
}
