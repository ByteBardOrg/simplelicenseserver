package storage

import (
	"encoding/json"
	"testing"
	"time"
)

func TestResolveImportTimesSharesOneTimeForOmittedSeats(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	explicit := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	given := time.Date(2025, 6, 1, 0, 0, 0, 0, time.UTC)
	licenses := []ImportLicense{
		{Key: "omitted-only", Activations: []ImportActivation{{Fingerprint: "a"}, {Fingerprint: "b"}}},
		{Key: "mixed", Activations: []ImportActivation{{Fingerprint: "a"}, {Fingerprint: "b", ActivatedAt: &explicit}}},
		{Key: "license-time-given", ActivatedAt: &given, Activations: []ImportActivation{{Fingerprint: "a"}}},
		{Key: "no-seats"},
		{Key: "skipped", Activations: []ImportActivation{{Fingerprint: "a"}}},
	}

	resolved := resolveImportTimes(licenses, []int{0, 1, 2, 3}, now)

	if licenses[0].Activations[0].ActivatedAt != nil {
		t.Fatalf("the caller's licenses must not be modified")
	}
	for i, activation := range resolved[0].Activations {
		if activation.ActivatedAt == nil || !activation.ActivatedAt.Equal(now) {
			t.Fatalf("seat %d: expected the shared import time, got %v", i, activation.ActivatedAt)
		}
	}
	if got := importActivatedAt(resolved[0]); got == nil || !got.Equal(now) {
		t.Fatalf("license activated_at must equal its seats' resolved time, got %v", got)
	}
	if got := importActivatedAt(resolved[1]); got == nil || !got.Equal(explicit) {
		t.Fatalf("expected the earliest seat (the explicit one), got %v", got)
	}
	if !resolved[1].Activations[1].ActivatedAt.Equal(explicit) {
		t.Fatalf("explicit seat times must be kept")
	}
	if got := importActivatedAt(resolved[2]); got == nil || !got.Equal(given) {
		t.Fatalf("an explicit license activated_at must be kept, got %v", got)
	}
	if got := importActivatedAt(resolved[3]); got != nil {
		t.Fatalf("a license without seats has no activated_at, got %v", got)
	}
	if resolved[4].Activations[0].ActivatedAt != nil {
		t.Fatalf("licenses that are not being inserted are left alone")
	}
	if resolved[0].importedAt == nil || !resolved[0].importedAt.Equal(now) {
		t.Fatalf("expected importedAt to be the shared time")
	}
}

func TestDecodeJSONObjectKeepsLargeIntegers(t *testing.T) {
	decoded, err := decodeJSONObject([]byte(`{"order_id": 9007199254740993, "list": [1.5, 9007199254740995]}`))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	encoded, _ := json.Marshal(decoded)
	if string(encoded) != `{"list":[1.5,9007199254740995],"order_id":9007199254740993}` {
		t.Fatalf("numbers changed: %s", encoded)
	}
}
