### Fixed

- The relay's pooled HTTP/2 read client now waits 15 s (was 2 s) for a health-ping ack, so a slow or bufferbloated link no longer kills healthy connections mid-response ("http2: client connection lost"). Dead-connection detection after sleep is now about 17 s instead of 4 s.
