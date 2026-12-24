# Notes for Claude

This repository is public: no addresses, host names, accounts or other details of a real NAS in code, commits, branches or PR text.

## Releasing

Pushing the tag does not release anything by itself: the workflow leaves a **draft**, which the Terraform Registry cannot see. A release is finished only when the registry lists the version. Do every step, in order, without stopping in between.

Push, PR, tag and publish need the user's go-ahead for that release. Never push to `main`, force-push or merge.

1. **Check the commit.** Lint, all tests and a build pass locally, `go generate ./...` changes nothing, and the diff holds no private data.
2. **Push the branch and open the PR.** Wait until Tests, Lint and Go Security Check succeed for that exact commit SHA. "Dependabot auto-approve" always shows a startup failure; ignore it.
3. **Push the tag**, on that same commit:
   ```bash
   git tag vX.Y.Z <sha> && git push origin refs/tags/vX.Y.Z
   ```
4. **Wait for the Release workflow** (`release.yaml`). GoReleaser builds and signs the files and creates the draft.
5. **Check the draft.** Download its files. `sha256sum -c` passes, and the number of files and the signing key are the same as in the previous release.
6. **Publish the draft.** For a beta:
   ```bash
   gh release edit vX.Y.Z --draft=false --prerelease --latest=false --notes-file <notes>
   ```
7. **Ask the user to press Resync** on the provider's page in the Terraform Registry, but only once the release is published: before that there is nothing to find. This is needed while the GitHub repository has no registry webhook (`gh api repos/{owner}/{repo}/hooks`).
8. **Confirm** that https://registry.terraform.io/v1/providers/smiron/synology/versions lists the version, and that `terraform init` installs it. Only then report the release as done.

While waiting, say which step the release is at and what the user has to do, if anything.
