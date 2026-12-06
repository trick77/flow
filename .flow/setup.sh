#!/usr/bin/env bash
# Flow runs this once per clone and after a sandbox rebuild. Git does not clone hooks: without this a
# session's push has no gate.
set -euo pipefail
make hooks
