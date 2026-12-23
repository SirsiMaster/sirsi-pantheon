- **A worker that keeps renewing its task lease is no longer stopped as stalled after 30 minutes.** Renewals
  alone hold it for at most 2 hours without any other durable change, and do not count as progress when its
  exit is scored. Worker prompts now ask for a renewal at least every 20 minutes on long work.
