### Fixed
- The router now closes its own dead-letter, saturated, throttled and breaker notices once the condition has cleared, checked after each send. Unknown conditions and items written by anyone else are left open; a recurrence reopens the notice.
