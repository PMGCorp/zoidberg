package s3store

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
)

// stsFake answers every request as STS would for GetCallerIdentity, and notes
// where the requests went.
type stsFake struct {
	mu    sync.Mutex
	hosts []string
	body  string
}

const callerXML = `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult><Arn>arn:aws:sts::123456789012:assumed-role/ops/alice</Arn><UserId>AROAEXAMPLE:alice</UserId><Account>123456789012</Account></GetCallerIdentityResult><ResponseMetadata><RequestId>r</RequestId></ResponseMetadata></GetCallerIdentityResponse>`

func (f *stsFake) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.hosts = append(f.hosts, r.URL.Scheme+"://"+r.URL.Host)
	f.mu.Unlock()
	body := f.body
	if body == "" {
		body = callerXML
	}
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/xml"}}, Body: io.NopCloser(bytes.NewBufferString(body)), Request: r}, nil
}

// isolated gives the SDK credentials and nothing else of the machine's.
func isolated(t *testing.T) {
	t.Helper()
	t.Setenv("AWS_ACCESS_KEY_ID", "AKIAEXAMPLE")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "secret-for-a-test")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_PROFILE", "")
	t.Setenv("AWS_CONFIG_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_SHARED_CREDENTIALS_FILE", t.TempDir()+"/none")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
}

func withSTS(t *testing.T, f *stsFake) {
	t.Helper()
	stsClientForTest = &http.Client{Transport: f}
	t.Cleanup(func() { stsClientForTest = nil })
}

// The identity is what STS says, asked at the partition's regional endpoint,
// whatever the environment names.
func TestCallerIdentity(t *testing.T) {
	isolated(t)
	f := &stsFake{}
	withSTS(t, f)
	// None of these may send the request anywhere else.
	t.Setenv("AWS_ENDPOINT_URL_STS", "http://127.0.0.1:1")
	t.Setenv("AWS_ENDPOINT_URL", "http://127.0.0.1:2")
	id, err := callerIdentity(context.Background(), []byte(`{"bucket": "b", "region": "eu-west-1"}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if id.ARN != "arn:aws:sts::123456789012:assumed-role/ops/alice" || id.UserID != "AROAEXAMPLE:alice" || id.Account != "123456789012" {
		t.Errorf("identity %+v", id)
	}
	if len(f.hosts) != 1 || f.hosts[0] != "https://sts.eu-west-1.amazonaws.com" {
		t.Errorf("asked at %v, want the regional endpoint", f.hosts)
	}
}

// A profile's endpoint_url for STS isn't read either.
func TestCallerIdentityIgnoresTheProfileEndpoint(t *testing.T) {
	isolated(t)
	cfgFile := t.TempDir() + "/config"
	text := "[default]\nregion = eu-west-1\nendpoint_url = http://127.0.0.1:3\nservices = fake\n\n[services fake]\nsts =\n  endpoint_url = http://127.0.0.1:4\n"
	if err := os.WriteFile(cfgFile, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AWS_CONFIG_FILE", cfgFile)
	f := &stsFake{}
	withSTS(t, f)
	if _, err := callerIdentity(context.Background(), []byte(`{"bucket": "b"}`), ""); err != nil {
		t.Fatal(err)
	}
	if len(f.hosts) != 1 || f.hosts[0] != "https://sts.eu-west-1.amazonaws.com" {
		t.Errorf("asked at %v, want the regional endpoint", f.hosts)
	}
}

// An endpoint the policy names is the one asked.
func TestCallerIdentityNamedEndpoint(t *testing.T) {
	isolated(t)
	f := &stsFake{}
	withSTS(t, f)
	if _, err := callerIdentity(context.Background(), []byte(`{"bucket": "b", "region": "eu-west-1"}`), "https://vpce-0abc.sts.eu-west-1.vpce.amazonaws.com"); err != nil {
		t.Fatal(err)
	}
	if len(f.hosts) != 1 || f.hosts[0] != "https://vpce-0abc.sts.eu-west-1.vpce.amazonaws.com" {
		t.Errorf("asked at %v", f.hosts)
	}
}

// A region nobody names is an error, not a guess.
func TestCallerIdentityNeedsARegion(t *testing.T) {
	isolated(t)
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	withSTS(t, &stsFake{})
	if _, err := callerIdentity(context.Background(), []byte(`{"bucket": "b"}`), ""); err == nil || !strings.Contains(err.Error(), "region") {
		t.Errorf("error %v", err)
	}
}

// An answer without a principal isn't an identity.
func TestCallerIdentityEmptyAnswer(t *testing.T) {
	isolated(t)
	withSTS(t, &stsFake{body: `<GetCallerIdentityResponse xmlns="https://sts.amazonaws.com/doc/2011-06-15/"><GetCallerIdentityResult></GetCallerIdentityResult></GetCallerIdentityResponse>`})
	if _, err := callerIdentity(context.Background(), []byte(`{"bucket": "b", "region": "eu-west-1"}`), ""); err == nil {
		t.Error("an empty answer was taken for an identity")
	}
}

// The client for STS trusts the system's roots and not a bundle of the person's
// choosing.
func TestSTSClientTrustsTheSystemRoots(t *testing.T) {
	t.Setenv("AWS_CA_BUNDLE", "/nowhere/ca.pem")
	c := stsClient()
	tr, ok := c.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs != nil {
		t.Errorf("transport %#v: want the system roots (no RootCAs)", c.Transport)
	}
	if tr.TLSClientConfig.MinVersion < 0x0303 {
		t.Errorf("minimum TLS version %#x", tr.TLSClientConfig.MinVersion)
	}
}
