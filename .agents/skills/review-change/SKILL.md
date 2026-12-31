---
name: review-change
description: Review a finished change of agent-context-manager with a fresh, read-only agent that did not write it. Use before the merge of a change to authorization, personal data, money, a schema, a public contract or concurrency, or when asked for an independent review.
---

# Review a change

The builder never grades its own work.

## 1. Start the reviewer

Start one new agent without this conversation. Prefer another model. It can read and run commands. It must not edit, commit or push. Give it only these:

- the request in the words of the requester, and the acceptance criteria
- the range of the diff, and the folder with the evidence
- this instruction:

> First write down what the request demands. Do this before you read the diff. Then try to refute the claim that the change is correct. Look for: a demand that is not met; a change that nobody asked for; a second copy of an existing helper; a fix in the wrong layer; a removed, skipped or loosened test; a mock on the path that must be proven; a check that cannot fail; a claim without evidence. Run up to three of the main claims yourself. Report at most ten findings, the worst first. Give each one a file, a line, a concrete failure, and how you confirmed it. Mark what you did not confirm. End with what you did not check.

Do not give it your summary or your opinion.

## 2. Handle the findings

1. Check each finding against the code.
2. Fix a valid one, with a check that fails without the fix. Record why you reject another one.
3. Review again after a fix that changes behavior. Stop after a round without a valid finding.
4. After three rounds with new valid findings, stop and question the design with the owner.

## Report

List each finding with its result: fixed, or rejected with the reason. Then name what neither of you verified.
