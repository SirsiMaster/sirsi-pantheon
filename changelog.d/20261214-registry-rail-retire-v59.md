## Fixed

- The `claude-apollo-m5-rail` worker prompt in the agent registry no longer tells the lane to start from the retired v59/c392 Plain baseline. It now says to start from the current MLX-first direction, with the runtime tuple UNBOUND until Rail supplies its MLX-first binding (router items 20261214-010454, 20261214-010645).
