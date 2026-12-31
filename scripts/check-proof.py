#!/usr/bin/env python3
"""Fail a pull request that does not show its proof and the handbook pages behind it.

It reads the event file of GitHub Actions. The reading key is on the last line of a
page, so a wrong or old page gives a wrong key. The check cannot see whether the
author understood the page, or whether a claim is true.
"""

import json
import os
import re
import sys
import urllib.error
import urllib.request
from collections.abc import Callable
from pathlib import Path

API = "https://api.github.com/repos/BonzTM/coding-handbook"
PAGES = ("agent-verification", "change-spec")
FIELDS = (
    "Spec",
    "Tests removed, skipped or loosened",
    "Stand-ins on the proven path",
    "Not verified",
    "Undo",
)
COLUMNS = 5
KEY = re.compile(r"^Reading key: `([a-z-]+)`$", re.MULTILINE)


def fetch(path: str, accept: str) -> str:
    headers = {"Accept": accept, "User-Agent": "check-proof"}
    if token := os.environ.get("GITHUB_TOKEN"):
        headers["Authorization"] = f"Bearer {token}"
    request = urllib.request.Request(f"{API}/{path}", headers=headers)  # noqa: S310 -- fixed https address
    with urllib.request.urlopen(request, timeout=20) as response:  # noqa: S310 -- fixed https address
        return str(response.read().decode())


def field(text: str, name: str) -> str:
    found = re.search(rf"^- {re.escape(name)}:[ \t]*(.*)$", text, re.MULTILINE)
    return found[1].strip() if found else ""


def section(body: str) -> str:
    plain = re.sub(r"<!--.*?-->", "", body.replace("\r\n", "\n"), flags=re.DOTALL)
    found = re.search(r"^## Proof[ \t]*\n(.*?)(?=^## |\Z)", plain, re.MULTILINE | re.DOTALL)
    return found[1] if found else ""


def check_claims(text: str) -> list[str]:
    rows = [line.strip().strip("|") for line in text.splitlines() if line.strip().startswith("|")]
    claims = [[cell.strip() for cell in re.split(r"(?<!\\)\|", row)] for row in rows[2:]]
    if not claims:
        return ["the proof table has no claim"]
    return [
        f"claim {number} has an empty cell"
        for number, cells in enumerate(claims, start=1)
        if len(cells) != COLUMNS or not all(cells)
    ]


def check_reading(text: str, read: Callable[[str, str], str]) -> list[str]:
    commit = field(text, "Handbook commit").strip("`")
    if not re.fullmatch(r"[0-9a-f]{40}", commit):
        return ["Handbook commit needs the full commit SHA of the handbook that you read"]
    state = json.loads(read(f"compare/main...{commit}", "application/vnd.github+json"))["status"]
    if state not in {"identical", "behind"}:
        return [f"handbook commit {commit} is not on the main branch of the handbook"]
    keys = dict(re.findall(r"([\w-]+)=`?([a-z-]+)`?", field(text, "Reading keys")))
    errors: list[str] = []
    for page in PAGES:
        path = f"contents/platform/process/{page}.md?ref={commit}"
        expected = KEY.search(read(path, "application/vnd.github.raw"))
        if expected is None:
            errors.append(f"{page}.md has no reading key at {commit}")
        elif keys.get(page) != expected[1]:
            errors.append(f"the reading key of {page} is wrong; read the page to its last line")
    return errors


def check(body: str, read: Callable[[str, str], str]) -> list[str]:
    text = section(body)
    if not text:
        return ["the description has no '## Proof' section; copy it from the template"]
    empty = [
        f"'{name}:' is empty; write 'none' if there is none"
        for name in FIELDS
        if not field(text, name)
    ]
    return [*check_claims(text), *empty, *check_reading(text, read)]


def main() -> int:
    event = json.loads(Path(os.environ["GITHUB_EVENT_PATH"]).read_text(encoding="utf-8"))
    try:
        errors = check(event["pull_request"]["body"] or "", fetch)
    except (urllib.error.URLError, TimeoutError) as error:
        errors = [f"the handbook could not be read: {error}"]
    for error in errors:
        sys.stdout.write(f"::error title=Proof::{error}\n")
    return 1 if errors else 0


if __name__ == "__main__":
    sys.exit(main())
