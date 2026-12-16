package s3store

import (
	"context"
	"crypto/tls"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/PMGCorp/zoidberg/store"
)

func init() { store.RegisterIdentity("s3", callerIdentity) }

// stsClientForTest, when a test in this package sets it, makes the requests to
// STS in place of the client below. It is a variable of this package and read
// from nowhere else: no environment variable or setting reaches it.
var stsClientForTest *http.Client

// stsClient is the HTTP client for STS. It does not use the SDK's: that one
// reads AWS_CA_BUNDLE and the profile's ca_bundle, which would let a person
// add a root of their own for the one service whose answer says who they are.
// It trusts the system's roots.
func stsClient() *http.Client {
	if stsClientForTest != nil {
		return stsClientForTest
	}
	return &http.Client{
		Timeout: 30 * time.Second,
		Transport: &http.Transport{
			Proxy:               http.ProxyFromEnvironment,
			DialContext:         (&net.Dialer{Timeout: 10 * time.Second}).DialContext,
			TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
			TLSHandshakeTimeout: 10 * time.Second,
		},
	}
}

// callerIdentity asks STS who the credentials that the store of these settings
// uses are. It sends the request to the regional endpoint of the AWS partition
// of the credentials' region, or to endpoint when one is given, and to nowhere
// the environment or the profile names: AWS_ENDPOINT_URL_STS, AWS_ENDPOINT_URL
// and endpoint_url are not read. A request to a fake server that answers with
// another person's name would make a name anyone could type.
func callerIdentity(ctx context.Context, settings []byte, endpoint string) (store.CallerIdentity, error) {
	var c settingsFile
	if err := json.Unmarshal(settings, &c, json.RejectUnknownMembers(true)); err != nil {
		return store.CallerIdentity{}, fmt.Errorf("%w (it takes bucket, prefix, region, endpoint and path_style)", err)
	}
	var opts []func(*config.LoadOptions) error
	if c.Region != "" {
		opts = append(opts, config.WithRegion(c.Region))
	}
	cfg, err := config.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return store.CallerIdentity{}, fmt.Errorf("s3store: %w", err)
	}
	if cfg.Region == "" {
		return store.CallerIdentity{}, errors.New("s3store: no region is known to ask AWS who this is: name one in the tool's state address, or set AWS_REGION")
	}
	// sts.New, not sts.NewFromConfig: only the latter reads the endpoint
	// settings of the environment and the profile.
	o := sts.Options{Region: cfg.Region, Credentials: cfg.Credentials, HTTPClient: stsClient()}
	if endpoint != "" {
		o.BaseEndpoint = aws.String(endpoint)
	}
	out, err := sts.New(o).GetCallerIdentity(ctx, &sts.GetCallerIdentityInput{})
	if err != nil {
		return store.CallerIdentity{}, fmt.Errorf("s3store: asking STS who this is: %w", err)
	}
	id := store.CallerIdentity{ARN: aws.ToString(out.Arn), UserID: aws.ToString(out.UserId), Account: aws.ToString(out.Account)}
	if id.ARN == "" || id.UserID == "" || id.Account == "" {
		return store.CallerIdentity{}, errors.New("s3store: STS answered without a principal, a user ID and an account")
	}
	return id, nil
}
