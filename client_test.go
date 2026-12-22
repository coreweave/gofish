//
// SPDX-License-Identifier: BSD-3-Clause
//

package gofish

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/coreweave/gofish/common"
	"github.com/coreweave/gofish/redfish"
)

const (
	errMsg = `{
      "code": "Base.1.0.GeneralError",
      "message": "A general error has occurred. See ExtendedInfo for more information.",
      "@Message.ExtendedInfo": [
          {
              "MessageId": "Base.1.0.PropertyValueNotInList",
              "Message": "The value Red for the property IndicatorLED is not in the list of acceptable values",
              "MessageArgs": [
                  "RED",
                  "IndicatorLED"
              ],
              "Severity": "Warning",
              "Resolution": "Remove the property from the request body and resubmit the request if the operation failed"
          },
          {
              "MessageId": "Base.1.0.PropertyNotWriteable",
              "Message": "The property SKU is a read only property and cannot be assigned a value",
              "MessageArgs": [
                  "SKU"
              ],
              "Severity": "Warning",
              "Resolution": "Remove the property from the request body and resubmit the request if the operation failed"
          }
      ]
  }`
	expectErrorStatus         = `{"error": ` + errMsg + "}"
	nonErrorStructErrorStatus = "Internal Server Error"
)

func testError(code int, t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		w.Write([]byte(expectErrorStatus)) //nolint
	}))
	defer ts.Close()

	_, err := Connect(ClientConfig{Endpoint: ts.URL, HTTPClient: ts.Client()})
	if err == nil {
		t.Error("Update call should fail")
	}
	errStruct, ok := err.(*common.Error)
	if !ok {
		t.Errorf("%d should return known error type: %v", code, err)
	}
	if errStruct.HTTPReturnedStatusCode != code {
		t.Errorf("The error code is different from %d", code)
	}
	errBody, err := json.MarshalIndent(errStruct, "  ", "    ")
	if err != nil {
		t.Errorf("Marshall error %v got: %s", errStruct, err)
	}
	if errMsg != string(errBody) {
		t.Errorf("Expect:\n%s\nGot:\n%s", errMsg, string(errBody))
	}
}

// TestError400 tests the parsing of error reply.
func TestError400(t *testing.T) {
	testError(400, t)
}

// TestError404 tests the parsing of error reply.
func TestError404(t *testing.T) {
	testError(404, t)
}

// TestErrorOther tests failures that do not return an Error struct
func TestErrorOther(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		w.Write([]byte(nonErrorStructErrorStatus)) //nolint
	}))
	defer ts.Close()

	_, err := Connect(ClientConfig{Endpoint: ts.URL, HTTPClient: ts.Client()})
	if err == nil {
		t.Error("connect should fail")
	}
	errStruct, ok := err.(*common.Error)
	if !ok {
		t.Errorf("call should return known error type: %v", err)
	}
	if errStruct.HTTPReturnedStatusCode != 500 {
		t.Errorf("The error code is different from 500")
	}
	if err.Error() != "500: Internal Server Error" {
		t.Errorf("Expected '500: %s', got '%s'", nonErrorStructErrorStatus, err.Error())
	}
}

// TestConnectContextTimeout
func TestConnectContextTimeout(t *testing.T) {
	// ctx will timeout very quickly
	ctx, cancel := context.WithTimeout(
		context.Background(),
		1*time.Microsecond)
	defer cancel()

	_, err := ConnectContext(
		ctx,
		ClientConfig{
			Endpoint: "https://testContextTimeout.com",
		})

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("Context should timeout")
	}
}

func TestServiceGetter(t *testing.T) {
	type serviceGetter interface {
		GetService() *Service
	}

	var sg serviceGetter = &APIClient{}
	if sg.GetService() != nil {
		t.Errorf("Empty client should return a nil service")
	}
}

// TestConnectContextCancel
func TestConnectContextCancel(t *testing.T) {
	// ctx will be cancelled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := ConnectContext(
		ctx,
		ClientConfig{
			Endpoint: "https://testContextCancel.com",
		})

	if !errors.Is(err, context.Canceled) {
		t.Error("Context should be cancelled")
	}
}

// TestConnectDefaultContextTimeout
func TestConnectDefaultContextTimeout(t *testing.T) {
	// ctx will timeout very quickly
	ctx, cancel := context.WithTimeout(
		context.Background(),
		1*time.Microsecond)
	defer cancel()

	_, err := ConnectDefaultContext(
		ctx,
		"https://testContextTimeout.com",
	)

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("Context should timeout")
	}
}

// TestConnectDefaultContextCancel
func TestConnectDefaultContextCancel(t *testing.T) {
	// ctx will be cancelled
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := ConnectDefaultContext(
		ctx,
		"https://testContextCancel.com",
	)

	if !errors.Is(err, context.Canceled) {
		t.Error("Context should be cancelled")
	}
}

func TestClientRunRawRequestNoURL(t *testing.T) {
	client := APIClient{sem: make(chan bool, 1)}

	_, err := client.runRawRequest("", "", nil, "") //nolint:bodyclose
	if err == nil {
		t.Error("Request without relative path should have failed")
	}

	if err.Error() != "unable to execute request, no target provided" {
		t.Errorf("Unexpected error response: %s", err.Error())
	}
}

// roundTripFunc records requests without sending them.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientRequestHost(t *testing.T) {
	for _, tt := range []struct {
		name, endpoint, target string
		wantURL                string // empty when the client must reject the target
	}{
		{"path", "https://bmc.example", "/redfish/v1", "https://bmc.example/redfish/v1"},
		{"path with port", "https://bmc.example:8443", "/redfish/v1", "https://bmc.example:8443/redfish/v1"},
		{"path with IPv6 endpoint", "https://[2001:db8::1]", "/redfish/v1", "https://[2001:db8::1]/redfish/v1"},
		{"at sign in path", "https://bmc.example", "/redfish/v1/a@b", "https://bmc.example/redfish/v1/a@b"},
		{"relative path after trailing slash", "https://bmc.example/", "redfish/v1", "https://bmc.example/redfish/v1"},
		{"host after userinfo", "https://bmc.example", "@other.example/x", ""},
		{"host after userinfo with port", "https://bmc.example:8443", "@other.example/x", ""},
		{"domain suffix", "https://bmc.example", ".other.example/x", ""},
		{"extra address digit", "https://192.0.2.1", "0/x", ""},
		{"different port", "https://bmc.example", ":8443/x", ""},
		{"relative path", "https://bmc.example", "redfish/v1", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			client := &APIClient{
				ctx:      context.Background(),
				endpoint: tt.endpoint,
				auth:     &redfish.AuthToken{Username: "user", Password: "pass", BasicAuth: true},
				sem:      make(chan bool, 1),
				HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					got = append(got, r.URL.String())
					return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Request: r}, nil
				})},
			}

			resp, err := client.Get(tt.target)
			if resp != nil {
				defer resp.Body.Close()
			}

			if tt.wantURL == "" {
				if err == nil || len(got) != 0 {
					t.Fatalf("expected no request and an error, got requests %q and error %v", got, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(got) != 1 || got[0] != tt.wantURL {
				t.Fatalf("expected one request to %q, got %q", tt.wantURL, got)
			}
		})
	}
}

func genTLSCert(t *testing.T) tls.Certificate {
	privateKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("failed to generate private key: %v", err)
	}

	notBefore := time.Now()
	notAfter := notBefore.Add(1 * time.Hour)

	template := x509.Certificate{
		// serial doesn't matter to us here and old golang needs it
		// newer golang versions can autogen
		SerialNumber:          big.NewInt(100),
		Subject:               pkix.Name{Organization: []string{"test"}},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}

	derBytes, err := x509.CreateCertificate(rand.Reader, &template, &template, &privateKey.PublicKey, privateKey)
	if err != nil {
		t.Fatalf("Failed to create certificate: %v", err)
	}

	return tls.Certificate{
		Certificate: [][]byte{derBytes},
		PrivateKey:  privateKey,
	}
}

func TestCertHashMonitoring(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(200)
		w.Write([]byte(`{}`)) //nolint
	}))
	defer ts.Close()

	client, err := Connect(ClientConfig{Endpoint: ts.URL, HTTPClient: ts.Client(), EnableTLSHashMonitoring: true})
	if err != nil {
		t.Error("connect should not fail")
	}

	if client.CertHash == "" {
		t.Error("cert hash should be present")
	}

	expectedHash := hex.EncodeToString(ts.Certificate().Signature)
	if expectedHash != client.CertHash {
		t.Error("cert hash mismatch")
	}

	svc, err := ServiceRoot(client)
	if err != nil || svc == nil {
		t.Error("failed to get service root")
	}

	client.HTTPClient.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify = true

	ts.TLS.Certificates = []tls.Certificate{genTLSCert(t)}
	if ts.Certificate() == nil || client.Cert == nil || !slices.Equal(ts.Certificate().Raw, client.Cert.Raw) {
		t.Error("certs not equal")
	}

	for i := 0; i < 5; i++ {
		_, err = ServiceRoot(client)
		if !errors.Is(err, ErrClientCertChanged) {
			t.Error("expecting client cert changed err")
		}
	}
}
