//go:build integration

package cli

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/credentials"

	"github.com/PMGCorp/zoidberg/engine"
	"github.com/PMGCorp/zoidberg/internal/versitytest"
	"github.com/PMGCorp/zoidberg/s3store"
)

type countRequests struct{ n *atomic.Int64 }

func (c countRequests) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return http.DefaultTransport.RoundTrip(r)
}

// An opened run is read again every few seconds, so a read of it must cost a
// few S3 requests, however many runs the history has.
func TestWatchOneRunCostsFewRequests(t *testing.T) {
	srv := versitytest.Start(t)
	var requests atomic.Int64
	st, err := s3store.New(t.Context(), s3store.Config{
		Bucket: srv.Bucket(t, "watch-cost"), Endpoint: srv.Endpoint, PathStyle: true, Region: "us-east-1",
		Credentials: credentials.NewStaticCredentialsProvider(versitytest.AccessKey, versitytest.SecretKey, ""),
		HTTPClient:  &http.Client{Transport: countRequests{&requests}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, logs := range []int{10, 200} {
		for i := range logs {
			key := fmt.Sprintf("site/release/deploy%03d", i)
			a, err := st.Dir(key).Audit().Appender(t.Context(), fmt.Sprintf("run%03d-%d", i, logs))
			if err != nil {
				t.Fatal(err)
			}
			// A minute apart, as runs are: the list stops at the logs too old to be in it.
			at := time.Date(2026, 12, 25, 12, i, 0, 0, time.UTC).Format(time.RFC3339)
			line := fmt.Sprintf(`{"run_id":"run%03d-%d","time":"%s","action":"site release deploy","step":"build","result":"failed"}`, i, logs, at)
			if err := a.Append([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
		}
		none := ""
		rd := &runReader{g: &globals{tool: "tool", config: &none, stateDir: &none}, st: st, q: runQuery{limit: 20}, commands: map[string]string{}}
		rd.steps = map[string][]engine.Step{}
		requests.Store(0)
		list := rd.read(t.Context(), nil)
		t.Logf("%d logs: list %d requests, %d runs, %v", logs, requests.Load(), len(list.list), list.err)
		requests.Store(0)
		one := rd.read(t.Context(), list.list[0].r)
		t.Logf("%d logs: one run %d requests, %v", logs, requests.Load(), one.err)
		if n := requests.Load(); one.err != nil || n >= 10 {
			t.Errorf("one run of %d logs: %d requests, %v", logs, n, one.err)
		}
	}
}
