#!/bin/sh
# GitHub hook variables take one file path, no arguments: ACTIONS_RUNNER_HOOK_JOB_STARTED points here.
exec sh "${0%-started.sh}.sh" started
