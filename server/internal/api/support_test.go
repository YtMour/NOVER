package api

import (
	"strings"
	"testing"
)

func TestSupportInputValidation(t *testing.T) {
	cases := []struct {
		name  string
		value string
		valid bool
	}{
		{name: "download category", value: "DOWNLOAD", valid: true},
		{name: "license category", value: "LICENSE", valid: true},
		{name: "refund category", value: "REFUND", valid: true},
		{name: "other category", value: "OTHER", valid: true},
		{name: "lowercase category", value: "download", valid: false},
		{name: "unknown category", value: "BILLING", valid: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := validSupportCategory(testCase.value); got != testCase.valid {
				t.Fatalf("validSupportCategory(%q) = %v, want %v", testCase.value, got, testCase.valid)
			}
		})
	}

	for _, status := range []string{"OPEN", "PENDING", "RESOLVED", "CLOSED"} {
		if !validSupportStatus(status) {
			t.Fatalf("validSupportStatus(%q) = false", status)
		}
	}
	if validSupportStatus("DONE") {
		t.Fatal("validSupportStatus(DONE) = true")
	}
	for _, priority := range []string{"LOW", "NORMAL", "HIGH"} {
		if !validSupportPriority(priority) {
			t.Fatalf("validSupportPriority(%q) = false", priority)
		}
	}
	if validSupportPriority("URGENT") {
		t.Fatal("validSupportPriority(URGENT) = true")
	}
}

func TestSupportBuyerLabelDoesNotExposeEntitlement(t *testing.T) {
	label := supportBuyerLabel("ent-0123456789abcdef")
	if label != "权益 ···CDEF" {
		t.Fatalf("supportBuyerLabel = %q", label)
	}
	if short := supportBuyerLabel("ab"); short != "权益" {
		t.Fatalf("supportBuyerLabel(short) = %q", short)
	}
}

func TestCleanSupportAttachmentName(t *testing.T) {
	cases := []struct {
		name  string
		raw   string
		want  string
		valid bool
	}{
		{name: "plain name", raw: "screenshot.png", want: "screenshot.png", valid: true},
		{name: "surrounding spaces", raw: "  report.pdf  ", want: "report.pdf", valid: true},
		{name: "unix traversal keeps base name", raw: "../../etc/passwd", want: "passwd", valid: true},
		{name: "windows path keeps base name", raw: `C:\Users\demo\截图 1.png`, want: "截图 1.png", valid: true},
		{name: "control characters dropped", raw: "log\tfile\x00.txt", want: "logfile.txt", valid: true},
		{name: "empty name rejected", raw: "   ", valid: false},
		{name: "dot rejected", raw: ".", valid: false},
		{name: "dot dot rejected", raw: "..", valid: false},
		{name: "directory only rejected", raw: "folder/", valid: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			got, ok := cleanSupportAttachmentName(testCase.raw)
			if ok != testCase.valid {
				t.Fatalf("cleanSupportAttachmentName(%q) ok = %v, want %v", testCase.raw, ok, testCase.valid)
			}
			if ok && got != testCase.want {
				t.Fatalf("cleanSupportAttachmentName(%q) = %q, want %q", testCase.raw, got, testCase.want)
			}
		})
	}

	long := strings.Repeat("a", supportAttachmentNameMaxRunes+20) + ".png"
	got, ok := cleanSupportAttachmentName(long)
	if !ok || len([]rune(got)) != supportAttachmentNameMaxRunes {
		t.Fatalf("long name = %q ok=%v, want %d runes", got, ok, supportAttachmentNameMaxRunes)
	}
}

func TestSupportAttachmentContentTypeWhitelist(t *testing.T) {
	cases := []struct {
		name        string
		fileName    string
		contentType string
		allowed     bool
	}{
		{name: "png", fileName: "shot.png", contentType: "image/png", allowed: true},
		{name: "uppercase png", fileName: "shot.PNG", contentType: "image/png", allowed: true},
		{name: "jpeg", fileName: "photo.jpeg", contentType: "image/jpeg", allowed: true},
		{name: "jpg", fileName: "photo.jpg", contentType: "image/jpeg", allowed: true},
		{name: "pdf", fileName: "invoice.pdf", contentType: "application/pdf", allowed: true},
		{name: "text log", fileName: "error.txt", contentType: "text/plain", allowed: true},
		{name: "zip", fileName: "logs.zip", contentType: "application/zip", allowed: true},
		{name: "executable", fileName: "payload.exe", allowed: false},
		{name: "double extension", fileName: "payload.png.exe", allowed: false},
		{name: "no extension", fileName: "payload", allowed: false},
		{name: "svg not allowed", fileName: "vector.svg", allowed: false},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			contentType, ok := supportAttachmentContentType(testCase.fileName)
			if ok != testCase.allowed {
				t.Fatalf("supportAttachmentContentType(%q) ok = %v, want %v", testCase.fileName, ok, testCase.allowed)
			}
			if ok && contentType != testCase.contentType {
				t.Fatalf("supportAttachmentContentType(%q) = %q, want %q", testCase.fileName, contentType, testCase.contentType)
			}
		})
	}
}

func TestSupportAttachmentLimit(t *testing.T) {
	cases := []struct {
		existing int
		reached  bool
	}{
		{existing: 0, reached: false},
		{existing: 1, reached: false},
		{existing: 9, reached: false},
		{existing: 10, reached: true},
		{existing: 11, reached: true},
	}
	for _, testCase := range cases {
		if got := supportAttachmentLimitReached(testCase.existing); got != testCase.reached {
			t.Fatalf("supportAttachmentLimitReached(%d) = %v, want %v", testCase.existing, got, testCase.reached)
		}
	}
}

func TestSupportAttachmentDisposition(t *testing.T) {
	cases := []struct {
		name     string
		fileName string
		want     string
	}{
		{
			name:     "ascii name",
			fileName: "report.pdf",
			want:     `attachment; filename="report.pdf"; filename*=UTF-8''report.pdf`,
		},
		{
			name:     "chinese name keeps fallback and rfc5987 value",
			fileName: "截图 1.png",
			want:     `attachment; filename="__ 1.png"; filename*=UTF-8''%E6%88%AA%E5%9B%BE%201.png`,
		},
		{
			name:     "quote is escaped out of the fallback",
			fileName: `a"b.txt`,
			want:     `attachment; filename="a_b.txt"; filename*=UTF-8''a%22b.txt`,
		},
		{
			name:     "empty name falls back to attachment literal",
			fileName: "",
			want:     `attachment; filename="attachment"; filename*=UTF-8''`,
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			if got := supportAttachmentDisposition(testCase.fileName); got != testCase.want {
				t.Fatalf("supportAttachmentDisposition(%q) = %q, want %q", testCase.fileName, got, testCase.want)
			}
		})
	}
}

func TestSupportAttachmentStorageKey(t *testing.T) {
	key, err := supportAttachmentStorageKey("tenant-1", "ticket-1", "attachment-1")
	if err != nil {
		t.Fatalf("supportAttachmentStorageKey error = %v", err)
	}
	if key != "tenants/tenant-1/support/ticket-1/attachment-1" {
		t.Fatalf("supportAttachmentStorageKey = %q", key)
	}
	if _, err := supportAttachmentStorageKey("tenant/../escape", "ticket-1", "attachment-1"); err == nil {
		t.Fatal("supportAttachmentStorageKey accepted a path traversal segment")
	}
	if _, err := supportAttachmentStorageKey("tenant-1", "ticket 1", "attachment-1"); err == nil {
		t.Fatal("supportAttachmentStorageKey accepted a whitespace segment")
	}
}
