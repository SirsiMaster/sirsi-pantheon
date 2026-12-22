- Router: stop following HTTP redirects for non-read requests and report their outcome as unknown, preventing automatic replay at a second endpoint. Refs: ADR-069.
  Invalid redirect locations are also kept out of error text.
  Cancellation remains available to standard, spool and legacy transports.
  Cancellation fixtures are bounded and check legacy request identity.
