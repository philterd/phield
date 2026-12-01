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
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/philterd/phield/internal/models"
	"github.com/segmentio/kafka-go"
	"github.com/segmentio/kafka-go/sasl"
	"github.com/segmentio/kafka-go/sasl/plain"
	"github.com/segmentio/kafka-go/sasl/scram"
)

type KafkaReader interface {
	ReadMessage(ctx context.Context) (kafka.Message, error)
	Close() error
}

type IngestProcessor interface {
	ProcessIngest(ctx context.Context, req models.IngestRequest) error
}

type Consumer struct {
	reader KafkaReader
	api    IngestProcessor

	// brokers and dialer are used for the connection check on start. A nil
	// dialer skips it.
	brokers []string
	dialer  *kafka.Dialer
}

// Options configures the connection to the brokers.
type Options struct {
	Brokers string
	Topic   string
	GroupID string

	TLSEnabled  bool
	TLSCAFile   string
	TLSCertFile string
	TLSKeyFile  string

	SASLMechanism string
	SASLUsername  string
	SASLPassword  string
}

// SASL mechanism names, as Kafka spells them.
const (
	MechanismPlain       = "PLAIN"
	MechanismScramSHA256 = "SCRAM-SHA-256"
	MechanismScramSHA512 = "SCRAM-SHA-512"
)

func NewConsumer(opts Options, processor IngestProcessor) (*Consumer, error) {
	dialer, err := newDialer(opts)
	if err != nil {
		return nil, err
	}

	// The SASL username and password are deliberately left out of this line.
	log.Printf("Initializing Kafka consumer for topic %s and brokers %s (TLS: %t, SASL: %s)",
		opts.Topic, opts.Brokers, dialer.TLS != nil, describeSASL(opts))
	if dialer.SASLMechanism != nil && dialer.TLS == nil {
		log.Println("WARNING: Kafka SASL is enabled without TLS. Credentials and counts are sent in plaintext.")
	}

	brokers := strings.Split(opts.Brokers, ",")
	return &Consumer{
		reader: kafka.NewReader(kafka.ReaderConfig{
			Brokers:  brokers,
			Topic:    opts.Topic,
			GroupID:  opts.GroupID,
			Dialer:   dialer,
			MinBytes: 10e3, // 10KB
			MaxBytes: 10e6, // 10MB
			// The group reader retries connection and authentication failures
			// internally rather than returning them from ReadMessage, so
			// without this a wrong password or certificate fails silently.
			ErrorLogger: kafka.LoggerFunc(func(msg string, args ...interface{}) {
				log.Printf("Kafka: "+msg, args...)
			}),
		}),
		api:     processor,
		brokers: brokers,
		dialer:  dialer,
	}, nil
}

// checkTimeout bounds the connection check for each broker.
const checkTimeout = 15 * time.Second

// CheckConnection connects to the brokers in turn until one accepts a TLS
// handshake, SASL authentication, and a request. The group reader retries
// failures indefinitely, so this reports a misconfiguration once, plainly, on
// start.
func (c *Consumer) CheckConnection(ctx context.Context) error {
	var errs []error
	for _, broker := range c.brokers {
		broker = strings.TrimSpace(broker)
		if err := c.checkBroker(ctx, broker); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", broker, explain(err, c.dialer.TLS != nil)))
			continue
		}
		return nil
	}
	return errors.Join(errs...)
}

func (c *Consumer) checkBroker(ctx context.Context, broker string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	conn, err := c.dialer.DialContext(ctx, "tcp", broker)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Under TLS 1.3 the client finishes its side of the handshake before the
	// broker checks the client certificate, so a rejection only shows up on
	// the first request.
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetDeadline(deadline); err != nil {
			return err
		}
	}
	_, err = conn.ApiVersions()
	return err
}

// explain adds the likely cause to a connection closed without a reason.
func explain(err error, tlsEnabled bool) error {
	if !tlsEnabled || !(errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET)) {
		return err
	}
	return fmt.Errorf("%w (the broker closed the connection; if it requires a client certificate, check PHIELD_KAFKA_TLS_CERT_FILE and PHIELD_KAFKA_TLS_KEY_FILE)", err)
}

// newDialer builds the dialer the reader uses for every broker connection,
// including the consumer group coordinator.
func newDialer(opts Options) (*kafka.Dialer, error) {
	// These match kafka-go's default dialer.
	dialer := &kafka.Dialer{
		Timeout:   10 * time.Second,
		DualStack: true,
	}

	tlsConfig, err := newTLSConfig(opts)
	if err != nil {
		return nil, err
	}
	dialer.TLS = tlsConfig

	mechanism, err := newSASLMechanism(opts)
	if err != nil {
		return nil, err
	}
	dialer.SASLMechanism = mechanism

	return dialer, nil
}

func newTLSConfig(opts Options) (*tls.Config, error) {
	if !opts.TLSEnabled {
		// Refuse rather than silently connecting in plaintext with
		// certificates the operator expected to be used.
		if opts.TLSCAFile != "" || opts.TLSCertFile != "" || opts.TLSKeyFile != "" {
			return nil, errors.New("kafka TLS certificate files are set but PHIELD_KAFKA_TLS_ENABLED is not true")
		}
		return nil, nil
	}

	cfg := &tls.Config{MinVersion: tls.VersionTLS12}

	// Without a CA file the system roots are used, which suits managed
	// services whose brokers present publicly trusted certificates.
	if opts.TLSCAFile != "" {
		pem, err := os.ReadFile(opts.TLSCAFile)
		if err != nil {
			return nil, fmt.Errorf("reading kafka TLS CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("kafka TLS CA file %s contains no PEM certificates", opts.TLSCAFile)
		}
		cfg.RootCAs = pool
	}

	if (opts.TLSCertFile == "") != (opts.TLSKeyFile == "") {
		return nil, errors.New("kafka TLS client certificate and key must be set together")
	}
	if opts.TLSCertFile != "" {
		cert, err := tls.LoadX509KeyPair(opts.TLSCertFile, opts.TLSKeyFile)
		if err != nil {
			return nil, fmt.Errorf("loading kafka TLS client certificate: %w", err)
		}
		cfg.Certificates = []tls.Certificate{cert}
	}

	return cfg, nil
}

func newSASLMechanism(opts Options) (sasl.Mechanism, error) {
	name := strings.ToUpper(strings.TrimSpace(opts.SASLMechanism))
	if name == "" {
		return nil, nil
	}
	if opts.SASLUsername == "" || opts.SASLPassword == "" {
		return nil, fmt.Errorf("kafka SASL mechanism %s requires a username and password", name)
	}

	switch name {
	case MechanismPlain:
		return plain.Mechanism{Username: opts.SASLUsername, Password: opts.SASLPassword}, nil
	case MechanismScramSHA256:
		return newScram(scram.SHA256, opts)
	case MechanismScramSHA512:
		return newScram(scram.SHA512, opts)
	default:
		return nil, fmt.Errorf("unsupported kafka SASL mechanism %q (supported: %s, %s, %s)",
			opts.SASLMechanism, MechanismPlain, MechanismScramSHA256, MechanismScramSHA512)
	}
}

func newScram(algo scram.Algorithm, opts Options) (sasl.Mechanism, error) {
	m, err := scram.Mechanism(algo, opts.SASLUsername, opts.SASLPassword)
	if err != nil {
		// Older versions of the SCRAM library echo the rejected character, so
		// the underlying error is not passed on.
		return nil, fmt.Errorf("kafka SASL %s: the username or password contains characters SASLprep rejects, such as emoji or unassigned code points", algo.Name())
	}
	return m, nil
}

func describeSASL(opts Options) string {
	name := strings.ToUpper(strings.TrimSpace(opts.SASLMechanism))
	if name == "" {
		return "disabled"
	}
	return name
}

func (c *Consumer) Start(ctx context.Context) {
	if c.dialer != nil {
		// A failed check is logged rather than fatal: the brokers may be
		// briefly unavailable, and the reader keeps retrying.
		if err := c.CheckConnection(ctx); err != nil {
			log.Printf("WARNING: Kafka connection check failed: %v", err)
		} else {
			log.Println("Kafka connection check succeeded")
		}
	}

	log.Println("Starting Kafka consumer loop...")
	for {
		m, err := c.reader.ReadMessage(ctx)
		if err != nil {
			if ctx.Err() != nil {
				log.Printf("Kafka consumer stopping: %v", ctx.Err())
				return
			}
			log.Printf("Error reading from Kafka: %v", err)
			continue
		}

		var req models.IngestRequest
		if err := json.Unmarshal(m.Value, &req); err != nil {
			log.Printf("Error unmarshaling Kafka message: %v", err)
			continue
		}

		if err := c.api.ProcessIngest(ctx, req); err != nil {
			log.Printf("Error processing Kafka ingest: %v", err)
		}
	}
}

func (c *Consumer) Close() error {
	return c.reader.Close()
}
