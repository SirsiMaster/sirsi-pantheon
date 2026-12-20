#!/bin/sh
# GitHub hook variables take one file path, no arguments: ACTIONS_RUNNER_HOOK_JOB_COMPLETED points here.
exec sh "${0%-completed.sh}.sh" completed
