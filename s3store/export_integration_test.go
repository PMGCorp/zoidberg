//go:build integration

package s3store

// Requests and IsLockRequest are requests and isLockRequest, for the tests of
// package s3store_test.
var (
	Requests      = requests
	IsLockRequest = isLockRequest
)
