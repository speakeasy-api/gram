# Version management with Changesets

[changesets]: https://github.com/changesets/changesets
[changesets-action]: https://github.com/changesets/action

## About

We use [Changesets][changesets] to manage versioning and changelogs for various packages in
this monorepo.

## When to skip a changeset

Pull request titles that start with `chore: ` can be merged without changesets.

These must contain changes with no tangible effect on the product. Otherwise, changeset is always required.

Example: `chore: fix typo in code comment`.

## Typical workflow

1. Commit some changes to a local branch.
2. Run `pnpm changeset`.
3. Select packages to update with `<SPACE>`.
4. The changeset file will be auto-committed.
5. Open a pull request.

_You can include multiple changesets in a single pull request if each affected
package contains distinct changes._

## Conventions

Use capital letters and proper grammar in your changelogs. Omit the qualifier prefix.

### ❌

```
---
dashboard: patch
---

fix: prevents double submit on upgrade button
```

### ✅

```
---
dashboard: patch
---

Prevent double submit on upgrade button <feel free to elaborate if it is warranted. you have room to breath here.>
```

## Release flow

Over time, several PRs will be merged and changesets will build up on `main`.
There will also be a "release" pull request that is automatically created by the
[changeset action][changesets-action]. Merging this PR to main constitutes
cutting a release which currently adds git tags and pushes them to remote
repository.

A maintainer merges the open `chore: version packages` pull request by hand.
Nothing approves or queues it automatically, so it stays open until someone
does:

1. Resolve any review that requests changes.
2. Approve it. gram-bot opened the pull request, so any maintainer can approve
   it.
3. Check that the ruleset's required checks are green on the current head.
4. Add it to the merge queue.

The merge pushes to `main`, which runs `.github/workflows/release.yaml` to
publish the packages and create the tags and GitHub releases.
