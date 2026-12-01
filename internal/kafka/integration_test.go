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
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/philterd/phield/internal/models"
	"github.com/segmentio/kafka-go"
)

// TestIntegration_SecureBroker reads a message through a broker that requires
// TLS and SASL. It is skipped unless PHIELD_IT_KAFKA_BROKERS is set. The other
// PHIELD_IT_KAFKA_* variables mirror the PHIELD_KAFKA_* settings, and
// PHIELD_IT_KAFKA_SASL_MECHANISM may hold several mechanisms, each with its
// own PHIELD_IT_KAFKA_<MECHANISM>_USERNAME and _PASSWORD.
func TestIntegration_SecureBroker(t *testing.T) {
	brokers := os.Getenv("PHIELD_IT_KAFKA_BROKERS")
	if brokers == "" {
		t.Skip("PHIELD_IT_KAFKA_BROKERS not set")
	}

	base := Options{
		Brokers:     brokers,
		TLSEnabled:  true,
		TLSCAFile:   os.Getenv("PHIELD_IT_KAFKA_TLS_CA_FILE"),
		TLSCertFile: os.Getenv("PHIELD_IT_KAFKA_TLS_CERT_FILE"),
		TLSKeyFile:  os.Getenv("PHIELD_IT_KAFKA_TLS_KEY_FILE"),
	}

	for _, mechanism := range []string{MechanismPlain, MechanismScramSHA256, MechanismScramSHA512} {
		user := os.Getenv("PHIELD_IT_KAFKA_" + envName(mechanism) + "_USERNAME")
		if user == "" {
			continue
		}
		t.Run(mechanism, func(t *testing.T) {
			opts := base
			opts.SASLMechanism = mechanism
			opts.SASLUsername = user
			opts.SASLPassword = os.Getenv("PHIELD_IT_KAFKA_" + envName(mechanism) + "_PASSWORD")
			opts.Topic = fmt.Sprintf("phield-it-%s-%d", envName(mechanism), time.Now().UnixNano())
			opts.GroupID = opts.Topic

			roundTrip(t, opts)

			if opts.TLSCertFile != "" {
				t.Run("missing client certificate is rejected", func(t *testing.T) {
					noCert := opts
					noCert.TLSCertFile, noCert.TLSKeyFile = "", ""
					c, err := NewConsumer(noCert, &mockIngestProcessor{})
					if err != nil {
						t.Fatal(err)
					}
					defer c.Close()
					if err := c.CheckConnection(context.Background()); err == nil || !strings.Contains(err.Error(), "bad certificate") {
						t.Errorf("expected a bad certificate error, got %v", err)
					}
				})
			}

			t.Run("wrong password is rejected", func(t *testing.T) {
				bad := opts
				bad.SASLPassword = "wrong-password"
				if err := produce(bad, []byte("{}")); !errors.Is(err, kafka.SASLAuthenticationFailed) {
					t.Errorf("expected an authentication failure, got %v", err)
				}
			})
		})
	}
}

func envName(mechanism string) string {
	switch mechanism {
	case MechanismScramSHA256:
		return "SCRAM_SHA_256"
	case MechanismScramSHA512:
		return "SCRAM_SHA_512"
	}
	return mechanism
}

func produce(opts Options, value []byte) error {
	dialer, err := newDialer(opts)
	if err != nil {
		return err
	}
	w := &kafka.Writer{
		Addr:                   kafka.TCP(opts.Brokers),
		Topic:                  opts.Topic,
		AllowAutoTopicCreation: true,
		Transport:              &kafka.Transport{TLS: dialer.TLS, SASL: dialer.SASLMechanism},
	}
	defer w.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// The first write can race topic creation, so retry briefly.
	for {
		err = w.WriteMessages(ctx, kafka.Message{Value: value})
		if err == nil || ctx.Err() != nil {
			return err
		}
		if _, ok := err.(kafka.Error); !ok {
			return err
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func roundTrip(t *testing.T, opts Options) {
	t.Helper()
	want := models.IngestRequest{SourceID: "it-source", PIITypes: map[string]int{"email": 3}}
	value, _ := json.Marshal(want)
	if err := produce(opts, value); err != nil {
		t.Fatalf("produce: %v", err)
	}

	processor := &mockIngestProcessor{}
	c, err := NewConsumer(opts, processor)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.CheckConnection(context.Background()); err != nil {
		t.Fatalf("connection check: %v", err)
	}
	// A new group starts at the first offset, so the message produced above
	// is read.
	defer c.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	go c.Start(ctx)

	for ctx.Err() == nil {
		if got := processor.processed(); len(got) > 0 {
			if got[0].SourceID != want.SourceID || got[0].PIITypes["email"] != 3 {
				t.Fatalf("unexpected message: %+v", got[0])
			}
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	t.Fatal("timed out waiting for the message")
}
