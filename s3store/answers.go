package s3store

import (
	"context"
	"strings"

	"github.com/PMGCorp/zoidberg/store"
)

// answersPrefix is where the answers are kept, under the store's prefix. With
// a bucket policy that lets a principal write only under answers/<its UserId>/,
// what is found under a writer's name is what that writer wrote.
const answersPrefix = "answers/"

var _ store.Answers = (*s3Store)(nil)

func (s *s3Store) answerKey(name string) (string, error) {
	if err := store.CheckAnswerName(name); err != nil {
		return "", err
	}
	return s.prefix + answersPrefix + name, nil
}

func (s *s3Store) PutAnswer(ctx context.Context, name string, data []byte) error {
	key, err := s.answerKey(name)
	if err != nil {
		return err
	}
	_, err = s.put(ctx, key, data, "", false)
	return err
}

func (s *s3Store) GetAnswer(ctx context.Context, name string) (store.Answer, error) {
	key, err := s.answerKey(name)
	if err != nil {
		return store.Answer{}, err
	}
	o, err := s.getObject(ctx, key)
	if err != nil {
		return store.Answer{}, err
	}
	return store.Answer{Data: o.data, Modified: o.modified}, nil
}

func (s *s3Store) DeleteAnswer(ctx context.Context, name string) error {
	key, err := s.answerKey(name)
	if err != nil {
		return err
	}
	if err := s.del(ctx, key, ""); err != nil && !isNotFound(err) {
		return err
	}
	return nil
}

func (s *s3Store) AnswerWriters(ctx context.Context) ([]string, error) {
	root := s.prefix + answersPrefix
	subs, err := s.prefixes(ctx, root)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(subs))
	for _, p := range subs {
		out = append(out, strings.TrimSuffix(strings.TrimPrefix(p, root), "/"))
	}
	return out, nil
}
