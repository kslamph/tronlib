package eventtool

import (
	"bytes"
	"os"
	"strings"
	"testing"

	"github.com/kslamph/tronlib/v2/internal/eventdata"
)

// The corpus has no tuple components, so a tuple event's topic hash cannot be
// derived and the entry could never match a log.
func TestGenerateSkipsTupleInputs(t *testing.T) {
	events := []SavedEvent{
		makeSavedEvent("Plain", []SavedInput{{Type: "uint256", Name: "n"}}),
		makeSavedEvent("Single", []SavedInput{{Type: "tuple"}, {Type: "address"}}),
		makeSavedEvent("Slice", []SavedInput{{Type: "address"}, {Type: "tuple[]"}}),
		makeSavedEvent("Fixed", []SavedInput{{Type: "tuple[2]"}}),
	}
	src, err := Generate(events)
	if err != nil {
		t.Fatalf("Generate: %v", err)
	}
	s := string(src)
	if !strings.Contains(s, `Name: "Plain"`) {
		t.Error("non-tuple event missing")
	}
	for _, name := range []string{"Single", "Slice", "Fixed"} {
		if strings.Contains(s, `"`+name+`"`) {
			t.Errorf("tuple event %s was generated", name)
		}
	}
}

// The checked-in table must be what the tracked corpus generates, with no tuples.
func TestTrackedBuiltinTableHasNoTuplesAndIsCurrent(t *testing.T) {
	events, err := decodeCorpus(eventdata.RegistryJSON)
	if err != nil {
		t.Fatal(err)
	}
	want, err := Generate(events)
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile("../../event/builtin_gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(got, []byte(`Type: "tuple`)) {
		t.Error("event/builtin_gen.go contains tuple inputs")
	}
	if !bytes.Equal(got, want) {
		t.Error("event/builtin_gen.go is stale; run go run ./cmd/eventtool generate")
	}
}
