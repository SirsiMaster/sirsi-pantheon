### Fixed: a queued message with an unknown outcome is now reported to its sender

When the relay retried a queued request and could not tell whether the service
had applied it (502 or an unconfirmed 2xx), it parked the envelope and said
nothing. The sender's next router command now prints that the message may or may
not have arrived, and to check before sending again. Nothing is re-sent.

Refs: ADR-069
