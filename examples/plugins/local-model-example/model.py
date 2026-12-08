#!/usr/bin/env python3
"""A deterministic Reflect command model for checking a local installation."""

import json
import sys


def main():
    request = json.load(sys.stdin)
    if request.get("version") != 1:
        sys.exit("Expected a version 1 Reflect model request")
    model = request["model"]
    count = len(request["messages"])
    text = f"{model} received {count} message{'s' if count != 1 else ''}."
    print(json.dumps({"text": text}))


if __name__ == "__main__":
    main()
