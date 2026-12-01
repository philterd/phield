/*
 * Copyright 2026 Philterd, LLC
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package kafka

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/segmentio/kafka-go"
)

// writeCert writes a self-signed certificate and its key as PEM files.
func writeCert(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "phield-test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile = filepath.Join(dir, "cert.pem")
	keyFile = filepath.Join(dir, "key.pem")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}

func TestNewDialer_Plaintext(t *testing.T) {
	d, err := newDialer(Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d.TLS != nil || d.SASLMechanism != nil {
		t.Errorf("expected no TLS or SASL, got TLS=%v SASL=%v", d.TLS, d.SASLMechanism)
	}
}

func TestNewDialer_TLS(t *testing.T) {
	certFile, keyFile := writeCert(t)

	t.Run("system roots", func(t *testing.T) {
		d, err := newDialer(Options{TLSEnabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if d.TLS == nil || d.TLS.RootCAs != nil {
			t.Errorf("expected TLS with system roots, got %+v", d.TLS)
		}
	})

	t.Run("CA and client certificate", func(t *testing.T) {
		d, err := newDialer(Options{TLSEnabled: true, TLSCAFile: certFile, TLSCertFile: certFile, TLSKeyFile: keyFile})
		if err != nil {
			t.Fatal(err)
		}
		if d.TLS.RootCAs == nil {
			t.Error("expected the CA file to set RootCAs")
		}
		if len(d.TLS.Certificates) != 1 {
			t.Errorf("expected one client certificate, got %d", len(d.TLS.Certificates))
		}
	})

	errorCases := map[string]Options{
		"files without enabling": {TLSCAFile: certFile},
		"missing CA file":        {TLSEnabled: true, TLSCAFile: filepath.Join(t.TempDir(), "missing.pem")},
		"CA file is not PEM":     {TLSEnabled: true, TLSCAFile: writeFile(t, "not a certificate")},
		"cert without key":       {TLSEnabled: true, TLSCertFile: certFile},
		"key without cert":       {TLSEnabled: true, TLSKeyFile: keyFile},
		"key file is not a key":  {TLSEnabled: true, TLSCertFile: certFile, TLSKeyFile: writeFile(t, "not a key")},
	}
	for name, opts := range errorCases {
		t.Run(name, func(t *testing.T) {
			if _, err := newDialer(opts); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func writeFile(t *testing.T, contents string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(p, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestNewDialer_SASL(t *testing.T) {
	for _, name := range []string{"PLAIN", "SCRAM-SHA-256", "SCRAM-SHA-512", "scram-sha-512"} {
		t.Run(name, func(t *testing.T) {
			d, err := newDialer(Options{SASLMechanism: name, SASLUsername: "phield", SASLPassword: "pw"})
			if err != nil {
				t.Fatal(err)
			}
			if d.SASLMechanism == nil {
				t.Fatal("expected a SASL mechanism")
			}
			if got := d.SASLMechanism.Name(); got != strings.ToUpper(name) {
				t.Errorf("expected mechanism %s, got %s", strings.ToUpper(name), got)
			}
		})
	}

	errorCases := map[string]Options{
		"unsupported":      {SASLMechanism: "GSSAPI", SASLUsername: "phield", SASLPassword: "pw"},
		"missing username": {SASLMechanism: "PLAIN", SASLPassword: "pw"},
		"missing password": {SASLMechanism: "SCRAM-SHA-512", SASLUsername: "phield"},
	}
	for name, opts := range errorCases {
		t.Run(name, func(t *testing.T) {
			if _, err := newDialer(opts); err == nil {
				t.Error("expected an error")
			}
		})
	}
}

func TestNewConsumer_DoesNotLogCredentials(t *testing.T) {
	const username = "do-not-log-this-username"
	const password = "do-not-log-this-password"

	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	c, err := NewConsumer(Options{
		Brokers:       "localhost:9092",
		Topic:         "t",
		GroupID:       "g",
		SASLMechanism: "SCRAM-SHA-512",
		SASLUsername:  username,
		SASLPassword:  password,
	}, &mockIngestProcessor{})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	if _, err := NewConsumer(Options{SASLMechanism: "BOGUS", SASLUsername: username, SASLPassword: password}, nil); err == nil {
		t.Fatal("expected an error")
	} else if strings.Contains(err.Error(), password) || strings.Contains(err.Error(), username) {
		t.Errorf("error contains a credential: %v", err)
	}

	const emojiPassword = "pw-\U0001F511"
	if _, err := NewConsumer(Options{SASLMechanism: "SCRAM-SHA-256", SASLUsername: username, SASLPassword: emojiPassword}, nil); err == nil {
		t.Fatal("expected SASLprep to reject the password")
	} else if strings.Contains(err.Error(), "\U0001F511") || strings.Contains(err.Error(), username) {
		t.Errorf("error contains a credential: %v", err)
	}

	if strings.Contains(buf.String(), password) || strings.Contains(buf.String(), username) {
		t.Errorf("log contains a credential: %s", buf.String())
	}
	if !strings.Contains(buf.String(), "SASL: SCRAM-SHA-512)") {
		t.Errorf("expected the log to name the mechanism, got: %s", buf.String())
	}
}

func TestCheckConnection(t *testing.T) {
	// A listener that accepts and immediately closes, as a broker does when
	// it rejects a client certificate.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			conn.Close()
		}
	}()

	c := &Consumer{
		brokers: []string{"127.0.0.1:1", ln.Addr().String()},
		dialer:  &kafka.Dialer{Timeout: 2 * time.Second, TLS: &tls.Config{}},
	}
	err = c.CheckConnection(context.Background())
	if err == nil {
		t.Fatal("expected the check to fail")
	}
	for _, want := range []string{"127.0.0.1:1", ln.Addr().String(), "PHIELD_KAFKA_TLS_CERT_FILE"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("expected the error to mention %s, got: %v", want, err)
		}
	}
}

func TestExplain(t *testing.T) {
	if got := explain(io.EOF, true); !errors.Is(got, io.EOF) || !strings.Contains(got.Error(), "client certificate") {
		t.Errorf("expected a client certificate hint, got %v", got)
	}
	if got := explain(io.EOF, false); got != io.EOF {
		t.Errorf("expected no hint without TLS, got %v", got)
	}
	other := errors.New("connection refused")
	if got := explain(other, true); got != other {
		t.Errorf("expected no hint for other errors, got %v", got)
	}
}
