# Skrá — GitHub Setup Checklist

One-time steps to do **on GitHub** after pushing this repo to a remote `origin`, so CI, image publishing, releases, and Renovate all work.
Nothing here changes the code; it's repository configuration.

## 1. Push the repo

```sh
git remote add origin git@github.com:<owner>/skra.git
git push -u origin main
```

CI (`.github/workflows/ci.yml`) runs on every push to `main`, on `v*` tags, and on pull requests (which build the image but never push it).
The image name is derived from the repo (`ghcr.io/<owner>/skra`), so nothing to configure there.

## 2. Actions permissions (required for image push + releases)

The workflows use the built-in `GITHUB_TOKEN` with job-scoped `permissions:` (`packages: write` for GHCR, `contents: write` for releases).
For those to take effect:

- **Settings → Actions → General → Workflow permissions**: leave the default or set **Read and write permissions**.
  If it is locked to read-only at the org/enterprise level, the image push and release upload will fail with a 403.

No custom repository **secrets** are required — `GITHUB_TOKEN` is provided automatically. (The only secrets Skrá needs are the `SKRA_*` runtime env vars **on the deployment host**, not in CI.)

## 3. Cut a release

Push a `vX.Y.Z` tag on a commit of `main`; there is nothing to click on GitHub.
The steps, and what the tag triggers, are in [Releases](development.md#releases).

## 4. Make the container image public (optional)

The first push creates the GHCR package as **private**.
For anonymous `docker pull`:

- **Repo → Packages → skra → Package settings → Change visibility → Public**, and confirm it's linked to this repository.

Leave it private if pulls should require `docker login ghcr.io`.

## 5. Enable Renovate

Renovate only runs once enabled — `renovate.json` alone does nothing:

- Install the **Renovate GitHub App** (github.com/apps/renovate) on the repo, **or** add a self-hosted `renovatebot/github-action` workflow.
  Merge the onboarding PR it opens.
- It then keeps Go modules, GitHub Actions SHAs, the Dockerfile builder image, and the vendored asset versions up to date (see [Vendored assets and dependency updates](../README.md#vendored-assets-and-dependency-updates) in the README).

## 6. Recommended hardening (optional)

- **Settings → Code security**: enable **Dependabot alerts** (vulnerability alerts complement Renovate's update PRs) and **secret scanning**.
- **Branch protection** on `main`: require a pull request with 0 approvals and the `test` and `docker` checks, and disallow force pushes.
- **Ruleset** on `main`: require one approval, with the repository admin role on the bypass list as *exempt*.
  Contributors then always need an approval, while the owner can merge their own pull requests, which GitHub does not let them approve.
- **Settings → General → Pull Requests**: allow only squash merging, with the pull request title and description as the commit message, and delete head branches automatically.
  The description becomes the commit message on `main`, so write it as one.
- Consider adding **CodeQL** if you want static security analysis on top of `govulncheck`.
