package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xCaptaiN09/wen/internal/qwen"
)

func TestRemoveAttachmentsKeepsUserImages(t *testing.T) {
	dir := t.TempDir()
	userImage := filepath.Join(dir, "wen-clip-user.png")
	pastedImage := filepath.Join(dir, "wen-clip-temporary.png")
	for _, path := range []string{userImage, pastedImage} {
		if err := os.WriteFile(path, []byte("image"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	attached := imageAttachments{
		paths:     []string{userImage, pastedImage},
		clipboard: map[string]bool{pastedImage: true},
	}
	attached.removeFrom(1)
	if _, err := os.Stat(pastedImage); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("clipboard file should have been removed, stat: %v", err)
	}
	attached.removeFrom(0)
	if _, err := os.Stat(userImage); err != nil {
		t.Fatalf("user image was removed: %v", err)
	}
}

func TestResumePrintsEntireThread(t *testing.T) {
	output, err := os.CreateTemp(t.TempDir(), "transcript")
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	original := os.Stdout
	os.Stdout = output
	defer func() { os.Stdout = original }()

	detail := &qwen.ChatDetail{ID: "conversation", Title: "Fixture"}
	for range 4 {
		detail.Thread = append(detail.Thread,
			qwen.HistoryMessage{Role: "user", Content: "question"},
			qwen.HistoryMessage{Role: "function", Content: "hidden tool result"},
			qwen.HistoryMessage{Role: "assistant", Content: "reply"})
	}
	printThread(detail)
	data, err := os.ReadFile(output.Name())
	if err != nil {
		t.Fatal(err)
	}
	transcript := string(data)
	if strings.Count(transcript, "question") != 4 || strings.Count(transcript, "reply") != 4 {
		t.Fatalf("incomplete transcript:\n%s", transcript)
	}
	if strings.Contains(transcript, "hidden tool result") {
		t.Fatal("transcript rendered an internal tool result")
	}
}

func TestLoadProjectInstructions(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{"AGENTS.md": "Instructions from agents", "WEN.md": "Instructions from wen"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if got := loadProjectInstructions(dir); !strings.Contains(got, "Instructions from agents") || strings.Contains(got, "Instructions from wen") {
		t.Fatalf("wrong project instructions: %s", got)
	}
	if err := os.Remove(filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got := loadProjectInstructions(dir); !strings.Contains(got, "Instructions from wen") {
		t.Fatalf("missing WEN.md fallback: %s", got)
	}
}
