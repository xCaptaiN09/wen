package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/xCaptaiN09/wen/internal/qwen"
)

func TestResumePickerPagesThroughChats(t *testing.T) {
	var first []qwen.ChatSummary
	for i := range 13 {
		first = append(first, qwen.ChatSummary{ID: fmt.Sprintf("chat-%02d", i+1)})
	}
	var fetched []int
	list := func(page int) ([]qwen.ChatSummary, error) {
		fetched = append(fetched, page)
		switch page {
		case 1:
			return first, nil
		case 2:
			return []qwen.ChatSummary{{ID: "older-1"}}, nil
		default:
			return nil, nil
		}
	}
	steps := []struct {
		page    int
		visible string
		action  string
	}{
		{1, "chat:chat-12", "older"},
		{2, "chat:chat-13", "older"},
		{3, "chat:older-1", "older"},
		{3, "chat:older-1", "newer"},
		{2, "chat:chat-13", "older"},
		{3, "chat:older-1", "chat:older-1"},
	}
	choose := func(title string, items []menuItem, _ int) (string, bool) {
		if len(steps) == 0 {
			t.Fatal("unexpected picker page")
		}
		step := steps[0]
		steps = steps[1:]
		has := func(value string) bool {
			return slices.ContainsFunc(items, func(item menuItem) bool { return item.value == value })
		}
		if !strings.HasSuffix(title, fmt.Sprintf("Page %d", step.page)) || !has(step.visible) || !has(step.action) {
			t.Fatalf("page %q items %+v, want page %d with %s and %s", title, items, step.page, step.visible, step.action)
		}
		if len(fetched) == 3 && step.page == 3 && has("older") {
			t.Fatal("end of history should hide Older chats")
		}
		return step.action, true
	}
	got, err := pickChat(list, choose)
	if err != nil || got != "older-1" {
		t.Fatalf("selected %q, error %v", got, err)
	}
	if len(steps) != 0 || !slices.Equal(fetched, []int{1, 2, 3}) {
		t.Fatalf("unvisited picker steps: %d, server pages fetched: %v", len(steps), fetched)
	}
}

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
	external := filepath.Join(t.TempDir(), "shared.md")
	if err := os.WriteFile(external, []byte("external fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(dir, "AGENTS.md")); err != nil {
		t.Fatal(err)
	}
	if got := loadProjectInstructions(dir); !strings.Contains(got, "Instructions from wen") || strings.Contains(got, "external fixture") {
		t.Fatalf("project instructions followed an external link: %s", got)
	}
}
