# Trend Detection Methods

Phield supports multiple methods for detecting trends and anomalies in PII counts. You can configure the method using the `PHIELD_TREND_METHOD` environment variable.

## Percentage Delta (`percentage_delta`)

The `percentage_delta` method compares each new count with the average count over a recent time window.

### How it Works
1.  **Window Average**: When a count arrives, Phield stores it, then averages the stored counts for that PII type from the same source, organization, and context whose timestamps fall within the window (`PHIELD_WINDOW_SIZE`, default 24 hours), measured back from the time the count is received. Because the count is stored first, the average includes the count being judged. A stored entry from that source, organization, and context that has no count for the PII type contributes 0.
2.  **Threshold Comparison**: An alert is triggered if the new count (`x`) is greater than the window average by more than a fixed percentage. No alert fires while the average is 0.

### Formula
```
average = (x + c1 + ... + cn) / (n + 1)
alert if  x > average × (1 + threshold)
```

Where:
*   `x`: The count being judged.
*   `c1` to `cn`: The other counts in the window.
*   `average`: The window average, which includes `x`.
*   `threshold`: Configurable value (e.g., `0.2` for 20%) set via `PHIELD_ALERT_THRESHOLD`.

Including `x` pulls the average toward it, so an increase reads smaller than it is against the earlier counts alone. The effect shrinks as the window holds more counts. With one earlier count of 100 in the window, a new count of 150 gives an average of 125 and an increase of 20% rather than 50%, so a threshold of `0.2` does not fire.

Because entries without the PII type count as 0, the first count of a PII type from a source, organization, and context that has already reported other types is compared with an average made up mostly of zeros. With `n` earlier entries in the window, it reads as an increase of `n` × 100%, so it alerts at any threshold below `n`.

A count whose timestamp is older than the window is stored but is not part of its own average.

### Use Case
Best for environments with stable, predictable data where any sudden increase of a certain magnitude is considered a risk.

---

## Z-Score (`z_score`)

The `z_score` (Standard Score) method is an adaptive thresholding model. It learns the normal volatility of each series and alerts when a count is statistically far above it.

### How it Works
1.  **Statistical Baseline**: For each series (source, organization, context, and PII type), Phield keeps the mean and standard deviation of every count the series has reported, using Welford's online algorithm. There is no window and no decay: an old count weighs as much as a recent one. `PHIELD_WINDOW_SIZE` does not apply.
2.  **Z-Score Calculation**: The new count is scored against the baseline as it stood before that count arrived.
3.  **Sensitivity Check**: An alert is triggered if the Z-Score exceeds a configurable sensitivity level.
4.  **Baseline Update**: The count then joins the baseline, whether or not it breached.

### Formula
```
z = (x - mean) / stddev
alert if  z > sensitivity
```

Where:
*   `x`: The count being judged.
*   `mean`: Mean of every earlier count in the series.
*   `stddev`: Population standard deviation of every earlier count in the series. No alert fires while it is 0.
*   `sensitivity`: Configurable value (default `3.0`) set via `PHIELD_SENSITIVITY`.

Because breaching counts join the baseline, a run of spikes raises the mean and widens the standard deviation, so later spikes in the same run score lower and may not alert. For the same reason, a series with a long history adapts slowly to a lasting change in volume.

### Key Features
*   **Adaptive**: Each series is judged against its own normal fluctuation.
*   **Warm-up Period**: No alert fires until the series has reported a minimum number of counts (default `20`, set via `PHIELD_WARMUP_COUNT`).
*   **Reduced False Positives**: In highly volatile environments, it prevents alerts for fluctuations that are within the normal range for that specific source.

### Use Case
Best for dynamic environments where PII counts vary significantly and a fixed percentage threshold would cause too many false alarms.

---

## Testing with Simulation

You can test both trend detection methods by using the `simulate_data.sh` script. This script allows you to quickly generate a baseline and then trigger a spike to see how Phield responds under different configurations.

### Testing Percentage Delta
1. Set the method: `export PHIELD_TREND_METHOD=percentage_delta`
2. Start Phield: `./phield`
3. Run simulation: `./simulate_data.sh`

### Testing Z-Score
1. Set the method: `export PHIELD_TREND_METHOD=z_score`
2. Start Phield: `./phield`
3. Run simulation: `./simulate_data.sh`

Note: When testing Z-Score, ensure the `ITERATIONS` in the simulation script is higher than the `PHIELD_WARMUP_COUNT` (default 20) to ensure the statistical model has enough data to start alerting.

---

## Fine-tuning with Replay

While simulation is great for initial testing, the **Replay Capability** is designed for fine-tuning Phield against your actual historical data.

By using the `/replay` endpoint, you can "test-drive" different sensitivity settings to see how many alerts they would have generated in the past. This helps you find the "sweet spot" between missing real spikes and being overwhelmed by false positives.

### Replay Workflow
1.  **Collect Data**: Run Phield in your environment for a few days to build up a history of PII counts.
2.  **Identify a Period**: Choose a timeframe (e.g., the last 24 hours) where you know a spike occurred, or where you received a false alert.
3.  **Run Replay**: Call `POST /replay` with your chosen timeframe and a new `test_threshold`.
4.  **Evaluate**: Review the `virtual_breaches_detected` and `breach_details` in the response.
5.  **Adjust**: If you still see too many false positives, increase the threshold (for `percentage_delta`) or sensitivity (for `z_score`) and replay again.
6.  **Apply**: Once satisfied, update your environment variables (`PHIELD_ALERT_THRESHOLD` or `PHIELD_SENSITIVITY`) and restart Phield.

### How Replay Differs from Live Detection

Replay rebuilds each series from the counts in the replay window, so its results estimate what live detection would have done rather than reproduce it exactly.

*   **Cooldown and mutes**: Replay reports every count that breaches. Live detection does not record a breach suppressed by the cooldown (`PHIELD_COOLDOWN_MINUTES`), so a sustained spike can appear many times in `virtual_breaches_detected` but once in the alert timeline.
*   **`z_score` baseline**: Replay's baseline starts empty at `start_time` and covers only the counts in the replay window, where live detection uses every count the series has reported. The warm-up period applies again from the start of the window.
*   **`percentage_delta` average**: Replay's average leaves out the count being judged, and skips entries that have no count for the PII type rather than counting them as 0, so the first appearance of a PII type does not alert in replay. Leaving out the count being judged makes replay more likely than live detection to report a breach on the same counts. Skipping entries makes it less likely, for a PII type missing from some of a source's entries. Replay also measures the window back from each count's timestamp rather than from when it was received, which agrees with live detection unless counts were sent with past timestamps.

See the [API Usage](api.md#replay-trend-analysis) page for the full replay API specification.
