# Inspecting the menu bar agent

Run `sirsi menubar inspect` to read the current user's menu bar launch-agent state. Add the global `--json` flag for the `sirsi.menubar.observation.v1` JSON record. The command does not start, stop, install, enable or remove an agent.

The report distinguishes the current and legacy agent labels, their loaded states, disabled overrides, whether their plist files are present, and the quarantine marker. An `unset` disabled override means no explicit override was observed; it does not prove an agent is enabled. JSON also includes the loaded agent's reported plist and program paths and process ID when available. These are local-sensitive details; review them before sharing the output. An unknown last exit status is omitted rather than represented as zero.

The observations are collected separately between the JSON start and end wall-clock timestamps and are **not atomic**. Clock adjustments can affect timestamp ordering. The launchd queries have a time limit; filesystem checks do not. A running agent does not prove that the menu bar is visible or responsive. If observation fails, the command exits nonzero and emits no observation on stdout. If registration was interrupted or its result is unknown, inspect the current state before taking further action; the inspection itself does not retry or recover a registration.
