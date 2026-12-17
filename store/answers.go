package store

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Answers is an optional part of a Store: the place where each person keeps
// what they answered, apart from the shared audit log. A name is a slash path
// whose first element is the writer, the identifier their credentials have in
// the store (for S3, the UserId AWS gives them). A Store that keeps the answers
// of every writer in one place can have a policy that lets each write only
// under their own name, so what a reader finds under a name was written by that
// writer; the reader takes the writer from the name, never from what is in it.
// A caller finds Answers by a type assertion, and a Store without it has none.
type Answers interface {
	// PutAnswer writes the answer at name, replacing one that is there.
	PutAnswer(ctx context.Context, name string, data []byte) error
	// GetAnswer reads the answer at name, or fails with ErrNotExist.
	GetAnswer(ctx context.Context, name string) (Answer, error)
	// DeleteAnswer removes the answer at name; none is not an error.
	DeleteAnswer(ctx context.Context, name string) error
	// AnswerWriters lists the first elements of the names that have an answer,
	// in order.
	AnswerWriters(ctx context.Context) ([]string, error)
}

// An Answer is what GetAnswer read, and when it was written, by the clock of
// the place that keeps it.
type Answer struct {
	Data     []byte
	Modified time.Time
}

// AnswerName joins the elements of a name. Only the first, the writer, is kept
// as it is; the others are escaped so that none holds a slash or is "." or "..".
func AnswerName(writer string, elems ...string) string {
	parts := []string{writer}
	for _, e := range elems {
		parts = append(parts, escapeElem(e))
	}
	return strings.Join(parts, "/")
}

func escapeElem(e string) string {
	switch e {
	case "":
		return "%00"
	case ".":
		return "%2E"
	case "..":
		return "%2E%2E"
	}
	return url.PathEscape(e)
}

// CheckAnswerName refuses a name that is not a writer and at least one more
// element, each of them with something in it that is not a path of its own.
func CheckAnswerName(name string) error {
	parts := strings.Split(name, "/")
	if len(parts) < 2 {
		return fmt.Errorf("answer name %q has no writer and element", name)
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." || strings.ContainsFunc(p, func(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }) {
			return fmt.Errorf("answer name %q has an element that is not allowed", name)
		}
	}
	return nil
}

func (s localStore) answerPath(name string) (string, error) {
	if err := CheckAnswerName(name); err != nil {
		return "", err
	}
	return filepath.Join(s.base, "answers", filepath.FromSlash(name)), nil
}

func (s localStore) PutAnswer(_ context.Context, name string, data []byte) error {
	path, err := s.answerPath(name)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".answer*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

func (s localStore) GetAnswer(_ context.Context, name string) (Answer, error) {
	path, err := s.answerPath(name)
	if err != nil {
		return Answer{}, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Answer{}, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return Answer{}, err
	}
	return Answer{Data: data, Modified: info.ModTime()}, nil
}

func (s localStore) DeleteAnswer(_ context.Context, name string) error {
	path, err := s.answerPath(name)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, ErrNotExist) {
		return err
	}
	return nil
}

func (s localStore) AnswerWriters(_ context.Context) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(s.base, "answers"))
	if err != nil {
		if errors.Is(err, ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	slices.Sort(out)
	return out, nil
}
