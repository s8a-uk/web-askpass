//go:build askpw_test

package access

// Only a binary built with -tags askpw_test (the e2e tests) reads ASKPW_ACCESS_CERTS_URL.
func init() { certsURLEnv = "ASKPW_ACCESS_CERTS_URL" }
