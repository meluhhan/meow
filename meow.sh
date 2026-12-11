#!/usr/bin/env bash
# Prints 'meow' N times, where N is the first argument (default 1).

n="${1:-1}"

if ! [[ "$n" =~ ^[0-9]+$ ]]; then
  echo "Error: '$n' is not a valid non-negative integer" >&2
  exit 1
fi

for ((i = 0; i < 10#$n; i++)); do
  echo "meow"
done
