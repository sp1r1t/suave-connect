# Publishing a version

What people install has to be traceable to the source: the checksums are in git, the programs come from the release, and
the plugin starts a program only when both agree.

## Once, when the repository is made

- Put the address of the releases into `plugin/RELEASES`, for example
  `https://github.com/OWNER/suave-connect/releases`. Until it is there, the plugin runs only what `./build.sh` made.
- Add a `LICENSE` and name it in the README.
- Say in the README how to install the plugin from GitHub.
- Turn on two-factor sign-in with a hardware key, and allow no long-lived tokens.
- Protect the default branch and the tags `v*`: signed commits and tags only, no force pushes, no deletions.
- Turn on immutable releases.
- In the marketplace people add, let the plugin's source name a tag or commit instead of `./plugin`, so that an update is a
  visible change of that line.

## Each version

1. Raise `version` in `plugin/.claude-plugin/plugin.json`.
2. Run `go test ./...`, then `./build.sh`, which writes `plugin/SHA256SUMS`. Commit both, signed.
3. Make a signed tag, `git tag -s v0.4.0`, and push it.
4. The workflow builds the programs again from the tag. It publishes them only if they are the ones in `SHA256SUMS`, with an
   attestation that says which workflow built them from which commit.
5. Check it as a user would: `gh attestation verify suave-connect-linux-amd64 --repo OWNER/suave-connect`, and install the
   plugin on a computer that has never had it.
6. Point the marketplace at the new tag.
