---
name: release
description: Cut a Skrá release — bump const Version in main.go, commit, and tag vX.Y.Z for minor releases (a tag makes CI publish the Docker image and a GitHub Release with binaries).
disable-model-invocation: true
---

Release convention: patch bumps are committed untagged; minor bumps get an annotated tag `vX.Y.Z`, and pushing the tag makes CI publish the Docker image and a GitHub Release with the Linux and macOS binaries.

## Steps

1. **Preflight.** Working tree must be clean and on `main`. Run the full gate locally; abort on any failure:
   ```sh
   gofmt -l . && go vet ./... && go test ./... && CGO_ENABLED=0 go build -trimpath -o skra .
   ```
2. **Decide the bump.** Read the current `const Version` in `main.go`. If the user gave a version or bump type in the arguments, use it; otherwise summarize the commits since the last release (`git log $(git describe --tags --abbrev=0)..HEAD --oneline`) and ask: patch (fixes, docs, internal) or minor (user-visible features).
3. **Bump.** Edit `const Version` in `main.go` to the new `X.Y.Z` (minor bump resets patch to 0).
4. **Open a PR.** Commit on a branch `release/X.Y.Z` and open a pull request titled `Release X.Y.Z: <one-line summary>`. The PR is squashed, so its description becomes the commit message on `main`.
5. **Wait for the merge.** Then update `main` and check that CI passed on the merged commit.
6. **Tag (minor only).** Tag the merged commit on `main`, never the branch commit, which squashing leaves behind: `git tag -a vX.Y.Z` with `Release X.Y.Z` and the release notes as the message.
7. **Confirm, then push the tag.** Show the user the commit, the tag, and what pushing triggers (Docker image and GitHub Release). Push only after explicit confirmation: `git push origin vX.Y.Z`.

Never push without confirmation, and never tag a patch release.
