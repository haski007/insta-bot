#!/usr/bin/env bash
# Offline tests of the instloader service: stubs only, outbound network blocked.
#
#   scripts/test_instloader.sh                  # every test
#   scripts/test_instloader.sh -m regression    # extra arguments go to pytest
#   scripts/test_instloader.sh --sim --run 1    # 100 /video cycles with interruptions
#
# The first run creates a virtualenv with the pinned versions (needs PyPI).
# INSTLOADER_TEST_VENV=<dir> uses an existing one instead.
set -euo pipefail
cd "$(dirname "$0")/.."

VENV="${INSTLOADER_TEST_VENV:-.venv-instloader-test}"
if [ ! -x "$VENV/bin/python" ]; then
  if command -v uv >/dev/null 2>&1; then
    uv venv --python 3.11 "$VENV"
    uv pip install --python "$VENV/bin/python" -r tests_instloader/requirements.txt
  else
    python3.11 -m venv "$VENV"
    "$VENV/bin/pip" install -r tests_instloader/requirements.txt
  fi
fi

export PYTHONDONTWRITEBYTECODE=1
if [ "${1:-}" = "--sim" ]; then
  shift
  exec "$VENV/bin/python" tests_instloader/sim_cycles.py "$@"
fi
exec "$VENV/bin/python" -m pytest tests_instloader "$@"
