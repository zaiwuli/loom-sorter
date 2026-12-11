package api

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestSortTaskDeepLinkContract pins the Loom -> Sorter single-task deep-link
// contract: Loom links to /?sort_task=<id>, App.vue routes it to the inbox,
// and InboxView resolves exactly that task (with sync fallback and a
// back-to-all exit) instead of silently dumping the full list.
func TestSortTaskDeepLinkContract(t *testing.T) {
	read := func(rel string) string {
		raw, err := os.ReadFile(filepath.Join("..", "..", "web", "src", rel))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		return string(raw)
	}
	app := read("App.vue")
	if !strings.Contains(app, "sort_task") {
		t.Fatalf("App.vue must honor the sort_task deep link")
	}
	inbox := read(filepath.Join("components", "InboxView.vue"))
	for _, want := range []string{"sort_task", "focusedTaskId", "查看全部任务", "resolveFocusedTask", "/api/v1/loom-bridge/sync"} {
		if !strings.Contains(inbox, want) {
			t.Fatalf("InboxView.vue missing deep-link contract element %q", want)
		}
	}
}
