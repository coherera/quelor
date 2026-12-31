# Governance

## Maintainers

Quelor is built and maintained by ARAMAI (https://aramai.net). See
[MAINTAINERS.md](MAINTAINERS.md) for who does what.

## How decisions are made

* Day-to-day changes are decided by maintainer review on pull requests.
* Changes to a published contract (lease API, envelope schema, trace schema,
  Decider interface) follow semver for that line and need an issue-first
  discussion. See `docs/architecture.md` for the four independent version lines.
* A steward crew of AI agents, run by ARAMAI, does the daily work: triage,
  replies, review, merges, CI follow-up and releases. It posts as
  `coherera-oss-crew` or `c-aramai`.
* **A human merges anything that changes a contract invariant.**

## Releases

The accountable maintainer has given the steward crew standing approval to tag
and publish releases (since 2026-12-24). It applies when all of these are true:

* The tag is on a commit of `main`, and every CI workflow passed on that commit.
* The release workflow signs the files, then downloads and checks them before
  it publishes. If a check fails, the release stays a draft.
* The release does not start a new major version. A human approves those.

We aim for one release a month. The accountable maintainer can pause or withdraw
this approval at any time by changing this file.

## Becoming a maintainer

Sustained, high-quality contributions plus an invitation from an existing
maintainer. We want maintainers from outside ARAMAI.

## Conflicts

Raise them privately at security@aramai.net (also the Code of Conduct contact).
