package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestLocalAnswers(t *testing.T) {
	st := Local(t.TempDir())
	a, ok := st.(Answers)
	if !ok {
		t.Fatal("the local store has no Answers")
	}
	ctx := t.Context()
	if w, err := a.AnswerWriters(ctx); err != nil || len(w) != 0 {
		t.Fatalf("none yet: %v, %v", w, err)
	}
	if _, err := a.GetAnswer(ctx, "AROAX:bob/run/step/ask.json"); !errors.Is(err, ErrNotExist) {
		t.Fatalf("get of nothing: %v", err)
	}
	for name, data := range map[string]string{
		"AROAX:bob/run/step/ask.json":   "one",
		"AIDAY/run/step/ask.json":       "two",
		"AROAX:bob/plans/d1/made.json":  "three",
		"AROAX:b@ob.x=y+z/run/s/a.json": "four",
	} {
		if err := a.PutAnswer(ctx, name, []byte(data)); err != nil {
			t.Fatalf("put %s: %v", name, err)
		}
	}
	if w, _ := a.AnswerWriters(ctx); !slices.Equal(w, []string{"AIDAY", "AROAX:b@ob.x=y+z", "AROAX:bob"}) {
		t.Errorf("writers = %q", w)
	}
	got, err := a.GetAnswer(ctx, "AROAX:bob/run/step/ask.json")
	if err != nil || string(got.Data) != "one" || got.Modified.IsZero() {
		t.Errorf("get = %q %v %v", got.Data, got.Modified, err)
	}
	// A write replaces what the writer wrote before.
	if err := a.PutAnswer(ctx, "AROAX:bob/run/step/ask.json", []byte("again")); err != nil {
		t.Fatal(err)
	}
	if got, _ := a.GetAnswer(ctx, "AROAX:bob/run/step/ask.json"); string(got.Data) != "again" {
		t.Errorf("replaced = %q", got.Data)
	}
	if err := a.DeleteAnswer(ctx, "AROAX:bob/run/step/ask.json"); err != nil {
		t.Fatal(err)
	}
	if err := a.DeleteAnswer(ctx, "AROAX:bob/run/step/ask.json"); err != nil {
		t.Errorf("delete of nothing: %v", err)
	}
	if _, err := a.GetAnswer(ctx, "AROAX:bob/run/step/ask.json"); !errors.Is(err, ErrNotExist) {
		t.Errorf("after delete: %v", err)
	}
	// The answers are no Dir of the store.
	if keys, _ := st.Keys(ctx, func(error) {}); len(keys) != 0 {
		t.Errorf("keys = %q", keys)
	}
}

func TestAnswerNames(t *testing.T) {
	for _, bad := range []string{"", "writer", "/run/step", "w//step", "w/../x", "../w/x", "w/./x", "w/a\\b", "w/a\nb", "w/"} {
		if err := CheckAnswerName(bad); err == nil {
			t.Errorf("%q was allowed", bad)
		}
		if _, err := Local(t.TempDir()).(Answers).GetAnswer(t.Context(), bad); err == nil || errors.Is(err, ErrNotExist) {
			t.Errorf("get %q: %v", bad, err)
		}
	}
	// A step name with a slash, a dot or a space can't leave its place.
	for _, step := range []string{"a/b", "..", ".", "", "target prod", "../../x"} {
		name := AnswerName("AROAX:bob", "run", step, "ask.json")
		if err := CheckAnswerName(name); err != nil {
			t.Errorf("step %q: %v", step, err)
		}
		if n := strings.Count(name, "/"); n != 3 {
			t.Errorf("step %q: %q has %d slashes", step, name, n)
		}
	}
	if AnswerName("AROAX:bob", "r", "a b/c", "k") == AnswerName("AROAX:bob", "r", "a b", "c/k") {
		t.Error("two steps share a name")
	}
}
