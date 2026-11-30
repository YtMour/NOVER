package api

import "testing"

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
