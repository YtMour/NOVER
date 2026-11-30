package api

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestParseNotificationUnreadOnly(t *testing.T) {
	cases := []struct {
		name  string
		value string
		want  bool
	}{
		{name: "empty", value: "", want: false},
		{name: "spaces", value: "   ", want: false},
		{name: "true", value: "true", want: true},
		{name: "uppercase true", value: "TRUE", want: true},
		{name: "one", value: "1", want: true},
		{name: "yes", value: " yes ", want: true},
		{name: "on", value: "on", want: true},
		{name: "false", value: "false", want: false},
		{name: "zero", value: "0", want: false},
		{name: "off", value: "off", want: false},
		{name: "unknown is not a filter", value: "maybe", want: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := parseNotificationUnreadOnly(testCase.value); got != testCase.want {
				t.Fatalf("parseNotificationUnreadOnly(%q) = %v, want %v", testCase.value, got, testCase.want)
			}
		})
	}
}

func TestNormalizeNotificationIDs(t *testing.T) {
	t.Run("trims and drops empty", func(t *testing.T) {
		got := normalizeNotificationIDs([]string{"  a  ", "", "   ", "b"})
		assertNotificationIDs(t, got, []string{"a", "b"})
	})

	t.Run("deduplicates keeping first-seen order", func(t *testing.T) {
		got := normalizeNotificationIDs([]string{"b", "a", "b", " a ", "c", "a"})
		assertNotificationIDs(t, got, []string{"b", "a", "c"})
	})

	t.Run("drops ids longer than the column", func(t *testing.T) {
		tooLong := make([]byte, notificationIDMaxLen+1)
		for index := range tooLong {
			tooLong[index] = 'x'
		}
		got := normalizeNotificationIDs([]string{string(tooLong), "ok"})
		assertNotificationIDs(t, got, []string{"ok"})
	})

	t.Run("caps the batch", func(t *testing.T) {
		raw := make([]string, 0, notificationMarkReadMaxIDs+25)
		for index := 0; index < notificationMarkReadMaxIDs+25; index++ {
			raw = append(raw, fmt.Sprintf("id-%03d", index))
		}
		got := normalizeNotificationIDs(raw)
		if len(got) != notificationMarkReadMaxIDs {
			t.Fatalf("normalizeNotificationIDs() length = %d, want %d", len(got), notificationMarkReadMaxIDs)
		}
		if got[0] != "id-000" || got[len(got)-1] != fmt.Sprintf("id-%03d", notificationMarkReadMaxIDs-1) {
			t.Fatalf("normalizeNotificationIDs() kept unexpected bounds: first=%q last=%q", got[0], got[len(got)-1])
		}
	})

	t.Run("nil and empty input", func(t *testing.T) {
		if got := normalizeNotificationIDs(nil); len(got) != 0 {
			t.Fatalf("normalizeNotificationIDs(nil) = %v", got)
		}
		if got := normalizeNotificationIDs([]string{}); len(got) != 0 {
			t.Fatalf("normalizeNotificationIDs(empty) = %v", got)
		}
	})
}

func TestResolveNotificationMarkRead(t *testing.T) {
	cases := []struct {
		name        string
		input       notificationReadInput
		wantAll     bool
		wantIDs     []string
		wantIDsKept bool
	}{
		{
			name:    "all flag wins over ids",
			input:   notificationReadInput{IDs: []string{"a", "b"}, All: true},
			wantAll: true,
		},
		{
			name:    "empty ids marks everything",
			input:   notificationReadInput{IDs: []string{"  ", ""}},
			wantAll: true,
		},
		{
			name:    "missing ids and no all marks everything",
			input:   notificationReadInput{},
			wantAll: true,
		},
		{
			name:        "explicit ids mark only the batch",
			input:       notificationReadInput{IDs: []string{"a", "a", " b "}},
			wantAll:     false,
			wantIDs:     []string{"a", "b"},
			wantIDsKept: true,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			all, ids := resolveNotificationMarkRead(testCase.input)
			if all != testCase.wantAll {
				t.Fatalf("resolveNotificationMarkRead() markAll = %v, want %v", all, testCase.wantAll)
			}
			if all && ids != nil {
				t.Fatalf("resolveNotificationMarkRead() ids = %v, want none when marking all", ids)
			}
			if testCase.wantIDsKept {
				assertNotificationIDs(t, ids, testCase.wantIDs)
			}
		})
	}
}

func TestOperatorNotificationJSONContract(t *testing.T) {
	readAt := time.Date(2026, 11, 30, 8, 0, 0, 0, time.UTC)
	payload, err := json.Marshal(operatorNotification{
		ID:           "notification-1",
		Kind:         "TICKET_CREATED",
		Title:        "新售后工单：文件无法下载",
		Body:         "类别：DOWNLOAD · 文件无法下载",
		ResourceType: "support_ticket",
		ResourceID:   "ticket-1",
		ReadAt:       &readAt,
		CreatedAt:    readAt.Add(-time.Minute),
	})
	if err != nil {
		t.Fatalf("marshal notification: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(payload, &decoded); err != nil {
		t.Fatalf("unmarshal notification: %v", err)
	}
	for _, key := range []string{"id", "kind", "title", "body", "resource_type", "resource_id", "read_at", "created_at"} {
		if _, ok := decoded[key]; !ok {
			t.Fatalf("notification JSON is missing %q: %s", key, payload)
		}
	}
	if decoded["read_at"] == nil {
		t.Fatalf("read_at should be a timestamp, got null: %s", payload)
	}

	unread, err := json.Marshal(operatorNotification{ID: "notification-2", CreatedAt: readAt})
	if err != nil {
		t.Fatalf("marshal unread notification: %v", err)
	}
	var unreadDecoded map[string]any
	if err := json.Unmarshal(unread, &unreadDecoded); err != nil {
		t.Fatalf("unmarshal unread notification: %v", err)
	}
	if value, ok := unreadDecoded["read_at"]; !ok || value != nil {
		t.Fatalf("unread read_at should be present and null: %s", unread)
	}
}

func assertNotificationIDs(t *testing.T, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("ids[%d] = %q, want %q (full: %v)", index, got[index], want[index], got)
		}
	}
}
