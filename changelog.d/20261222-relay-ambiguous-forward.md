- **The relay no longer sends a write again when it cannot tell whether the first try arrived.**
  Such a write could be applied twice. It is now reported as OUTCOME UNKNOWN and kept for checking,
  both for new requests and for ones already waiting. A write that certainly never left is still
  held and sent in order, and reads are retried as before.
