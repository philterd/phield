# Changelog

All notable changes to Phield are recorded here.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and Phield follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## Unreleased

### Ingestion

- The Kafka consumer can connect over TLS, with an optional CA file and client certificate, and authenticate with SASL `PLAIN`, `SCRAM-SHA-256`, or `SCRAM-SHA-512`. Inconsistent settings stop Phield on start rather than falling back to plaintext.
- Kafka connection and authentication errors are logged. They were previously retried silently.
- On start, Phield checks that it can connect and authenticate to the Kafka brokers, and logs a warning naming the cause if it cannot.

## 1.0.0

Initial release.

### Ingestion

- `POST /ingest` accepts PII type counts, grouped for analysis by source, organization, and context.
- Counts can also be consumed from a Kafka topic, with consumer group management so several instances share the load.
- Requests are validated. A count without a source, without counts, with a negative count, or with a PII type name that cannot be stored is rejected with `400 Bad Request` and is not stored.

### Trend detection

- Two detection methods: `percentage_delta`, which alerts on a fractional increase over the moving average, and `z_score`, which alerts on statistical significance.
- The `z_score` baseline is maintained with Welford's algorithm, so each series learns its own normal volatility, and alerts are held back until a warm-up period has passed.
- Alert cooldown suppresses repeat alerts for a series, and the cooldown resets after a run of normal counts.
- `POST /mute` suppresses alerts for a context for a set number of minutes. Muting affects alerting only: baselines, the warm-up counter, and the back-to-normal reset all keep advancing, and a breach detected during a mute is recorded without being notified.
- `POST /replay` re-runs detection over historical counts with a test threshold, reporting what would have alerted without sending notifications, recording breaches, or changing stored baselines. Under `z_score`, replay maintains each series' statistics incrementally, so replaying a long history costs time proportional to its length rather than to its square.

### Storage

- MongoDB time-series collections for persistent storage, with the collection and indexes created on first connection.
- Ephemeral in-memory storage when no MongoDB is configured, which the logs and the dashboard both state plainly.
- Baseline updates are versioned, so counts for the same series arriving at two instances at once are not lost.
- `/ingest` latency samples expire after `PHIELD_METRICS_RETENTION_DAYS`, seven days by default.

### Alerting

- Structured log alerts, with optional Slack and PagerDuty notifications.

### Dashboard

- Built-in web dashboard at `/dashboard`, also served from `/`, showing summary metrics, PII type breakdown, volume over time, baseline against current traffic, source to context flows, and an alert timeline.
- The same data is available as JSON under `/api/dashboard/`.

### Operations

- Optional API key authentication through `PHIELD_API_KEY`, required on `/ingest`, `/mute`, and `/replay`. The reads that stay open return aggregate counts and contain no PII.
- HTTPS with a certificate that the container generates on start, so each container has its own rather than one shared by every image pull. A mounted certificate is used as-is.
- Prometheus metrics at `/metrics` and a health check at `/health` reporting `status` and `applicationVersion`.
- Replay is bounded: `PHIELD_MAX_REPLAY_HOURS` caps the window it may scan, `PHIELD_MAX_REPLAY_BREACH_DETAILS` caps how many breaches come back in full (with `breach_details_truncated` set when the list is short), and `PHIELD_MAX_CONCURRENT_REPLAYS` caps how many run at once. An `end_time` before `start_time` is rejected rather than reported as no breaches.
- Graceful shutdown on `SIGINT` and `SIGTERM`.
- Configuration entirely through environment variables. See the [configuration reference](https://philterd.github.io/phield/configuration/).
