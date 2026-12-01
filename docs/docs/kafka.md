# Kafka Ingestion

Phield can consume PII counts directly from a Kafka topic. This allows for real-time monitoring of PII trends in high-volume environments where data is already being published to Kafka.

## Configuration

To enable Kafka ingestion, you must provide the list of Kafka brokers. Other settings like the topic and group ID have sensible defaults but can be overridden.

| Variable | Description | Default |
|----------|-------------|---------|
| `PHIELD_KAFKA_BROKERS` | Comma-separated list of Kafka brokers (e.g., `localhost:9092`). If provided, Kafka consumption is enabled. | `""` |
| `PHIELD_KAFKA_TOPIC` | Kafka topic to consume PII counts from. | `phield-pii-counts` |
| `PHIELD_KAFKA_GROUP_ID` | Kafka consumer group ID. | `phield` |
| `PHIELD_KAFKA_TLS_ENABLED` | Connect to the brokers over TLS. | `false` |
| `PHIELD_KAFKA_TLS_CA_FILE` | PEM file of CA certificates used to verify the brokers. If not set, the system roots are used. | `""` |
| `PHIELD_KAFKA_TLS_CERT_FILE` | PEM client certificate, for brokers that require one. Set with `PHIELD_KAFKA_TLS_KEY_FILE`. | `""` |
| `PHIELD_KAFKA_TLS_KEY_FILE` | PEM private key for the client certificate. | `""` |
| `PHIELD_KAFKA_SASL_MECHANISM` | SASL mechanism: `PLAIN`, `SCRAM-SHA-256`, or `SCRAM-SHA-512`. If not set, SASL is disabled. | `""` |
| `PHIELD_KAFKA_SASL_USERNAME` | SASL username. Required when a mechanism is set. | `""` |
| `PHIELD_KAFKA_SASL_PASSWORD` | SASL password. Required when a mechanism is set. | `""` |

## Security

TLS and SASL are configured independently, so Phield can connect to plaintext, `SSL`, `SASL_PLAINTEXT`, and `SASL_SSL` listeners. Confluent Cloud, and Amazon MSK with SCRAM authentication, use `SASL_SSL`.

For example, to connect with SCRAM-SHA-512 over TLS to brokers whose certificates are signed by a private CA:

```bash
PHIELD_KAFKA_BROKERS=broker-1.example.com:9096,broker-2.example.com:9096
PHIELD_KAFKA_TLS_ENABLED=true
PHIELD_KAFKA_TLS_CA_FILE=/etc/phield/kafka-ca.pem
PHIELD_KAFKA_SASL_MECHANISM=SCRAM-SHA-512
PHIELD_KAFKA_SASL_USERNAME=phield
PHIELD_KAFKA_SASL_PASSWORD=<password>
```

Phield checks these settings on start and exits with an error if they are inconsistent: an unsupported mechanism, a mechanism without a username or password, a client certificate without its key, or certificate files set while `PHIELD_KAFKA_TLS_ENABLED` is not `true`. It does not fall back to a plaintext connection.

On start, Phield connects to the brokers once, completing the TLS handshake, SASL authentication, and a request, and logs whether that succeeded. A failed check is logged as a warning naming the cause, such as `tls: bad certificate` for a missing or rejected client certificate, or `SASL Authentication Failed`. It does not stop Phield, since the brokers may be briefly unavailable, and the consumer keeps retrying. If a broker closes the connection without giving a reason, the warning suggests checking the client certificate settings.

Authentication failures are also logged while consuming. The SASL username and password are never logged. SASL without TLS sends the credentials (in the clear for `PLAIN`) and the counts unencrypted, and Phield logs a warning when it is configured that way.

Other SASL mechanisms, including GSSAPI (Kerberos), OAUTHBEARER, and AWS IAM authentication for Amazon MSK, are not supported.

## Message Format

The Kafka consumer expects JSON messages in the same format as the [`/ingest` API endpoint](api.md#ingest-pii-counts), which describes each field.

Example message:

```json
{
  "timestamp": "2026-04-24T14:34:00Z",
  "source_id": "server-01",
  "organization": "default",
  "context": "default",
  "pii_types": {
    "credit-card": 5,
    "email": 12,
    "ssn": 1,
    "name": 45
  }
}
```

## How it Works

When `PHIELD_KAFKA_BROKERS` is set, Phield starts a background consumer that listens to the specified topic. Each message received is processed identically to an HTTP ingestion request:

1. The JSON is parsed and validated against the same rules as the [ingest API](api.md#validation). A message that fails either step is logged and skipped, and the consumer moves on to the next message.
2. The PII counts are stored in the configured storage (MongoDB or In-Memory).
3. Trend analysis is performed for each PII type.
4. If a trend breach is detected, notifications are sent via the configured channels.

`PHIELD_API_KEY` does not apply to Kafka messages. Use the broker's authentication and ACLs, described under [Security](#security), to control who can write to the topic.

## Delivery

Phield commits an offset as it reads each message, so delivery is at most once. A message that fails to parse, fails validation, or cannot be stored is logged and skipped, and the consumer moves on. It is not retried, and Phield will not see it again.

That suits a counts feed, where a missing data point widens the gap in a baseline rather than corrupting it. If a count must not be lost, keep the record on the producing side, or send it to `POST /ingest`, which reports a failure to the caller in the response.

## Benefits of Kafka Ingestion

- **Scalability**: Kafka handles high throughput and provides buffering.
- **Decoupling**: Phield can consume data asynchronously without affecting the performance of the producing services.
- **Reliability**: Phield's Kafka consumer uses group management, allowing for multiple instances to share the load and provide failover.

When several instances share one MongoDB, counts for the same source, organization, context, and PII type can arrive at two of them at once. Each instance updates that baseline with a versioned write, and an instance whose write is rejected because another got there first redoes its analysis against the current baseline. No count is dropped from the baseline, and an alert is raised only after the baseline it came from has been stored.
