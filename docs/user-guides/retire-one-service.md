# Retire one launchd service you own

macOS only. Stops one user service, takes its plist out of `LaunchAgents`, and keeps the way back.
It does not loosen any rule: a bare `launchctl bootout` is still refused.

## Before you can use it

- A reviewed change adds the exact label to your entry's `retire_services` in `.agents/idea-router/agents.json`.
- The registry on this machine is pinned (the reviewed copy, not a working checkout).
- You run it from your own registered, running thread (`SIRSI_AGENT_ID`, `SIRSI_THREAD_ID`). Never with `sudo`.

## Use it

```sh
sirsi maat repair retire-service com.example.probe                      # preview, changes nothing
sirsi maat repair retire-service com.example.probe --confirm --binding <binding>
sirsi maat repair retire-service com.example.probe --restore            # preview the way back
sirsi maat repair retire-service com.example.probe --restore --confirm --binding <binding>
```

- The preview shows the label, plist path and SHA-256, PID or loaded state, program path, owner and binding.
- The binding covers that state. If anything changed (a new PID counts), preview again.
- Stopping the service ends its running processes.

## What it does, in order

| State | Meaning |
|---|---|
| `saved` | Plist copy and facts written. The job is still loaded. |
| `stop-unknown` | `launchctl` gave no usable answer. Unknown is never "gone". |
| `stopped` | `launchctl print` says the label is not found. |
| `retired` | The plist is in the evidence folder, and a second read a few seconds later agrees. |
| `came-back` | A failure: the job is loaded again, or the plist was written again. Both facts are printed. |
| `restore-failed` | The plist is back but the job is not shown as loaded (a disabled service stays disabled). |
| `restored` | The plist, and the loaded state it had, are back. |

In any state between, the output gives both exits: finish (`--confirm`) or undo (`--restore`).
For `came-back`, find what writes or loads the service (installer, parent process) first.

## Never retired, even if listed

The router relay, its guard, wake loops and other router services, Horus, the model broker,
supervisors, the menubar, Ma'at's controllers, headless workers, CI runners, `com.apple.*`,
and any label in anyone's `lifecycle_services`.

## Evidence

- `~/.sirsi/evidence/retired-services/<label>/<first 16 of plist SHA-256>/`, folder 0700, files 0600.
- A plist can hold secrets. Its contents are never printed.
- Nothing deletes it. Delete it by hand once you will not restore.

## Limit

- The owner check matches a name claim to a running thread. It is **not** proof against a hostile
  process of the same user. The protection is the reviewed list and the way back.
- A job that is loaded from a plist outside `~/Library/LaunchAgents` is refused.
