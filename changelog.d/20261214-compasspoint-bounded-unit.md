## Fixed

- The CompassPoint builder lane (`claude-m5-compasspoint`) dispatch prompt now bounds one wake to at most three durable steps (ack/close an item, or claim one task and record progress). The $1 headless session previously spent its whole budget reading the ~95-item queue and ~345-task ledger before any durable step, so the wake loop scored it as no progress and quarantined the lane.
