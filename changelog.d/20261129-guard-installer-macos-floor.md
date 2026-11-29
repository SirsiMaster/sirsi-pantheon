Fix guard installer release builds to target macOS 13 using a fresh cgo cache and verify the resulting minimum version before signing. This build check does not replace testing on older macOS hosts.
