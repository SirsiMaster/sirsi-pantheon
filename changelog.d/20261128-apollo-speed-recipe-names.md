### Fixed
- Apollo speed: the Apollo screen, `apollo overview` and `apollo telemetry` show the median decode speed of Apollo's answers of 32+ tokens in the last hour ("about 67 tokens/s"), or "No recent answers". A speed from a shorter request (a self-test, a one-word reply) is never shown.
- Apollo machines list Fleet Care deployments by friendly model name, flag "model not installed" and a failing self-test.
- Stack Lab names quantization-aware builds plainly ("Gemma 4 12B (4-bit, quantization-aware)"); the q4g32 detail stays in the model ID under Details.
