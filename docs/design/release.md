# Releases

A release is one commit of `main`, built by GitHub Actions from its tag. The owner pushes the tag, and nothing else publishes a version.

## What a release consists of

| File | Contents |
|---|---|
| `tugg-<version>-<system>-<machine>.tar.gz` | The program for macOS and Linux (`darwin`, `linux`) on `arm64` and `amd64`, its license and those of what it holds |
| `install.sh` | Puts the program of this version in place |
| `SHA256SUMS` | The checksums of all files |

The notes are the version's section of `CHANGELOG.md`; without one, there is no release.

## Installing

```bash
curl -fsSL https://tugg.gotry.io/install.sh | sh
```

The script holds the version and the checksums of its archives. It downloads the one for this system, compares, puts the program into `~/.local/bin` in one step and runs `tugg setup`, which shows what it will place and asks. Without a terminal it says how to do that later, and `--yes` agrees beforehand. It needs neither root nor a package manager, and [the only list](../architecture.md#what-tugg-places-on-a-machine) of what is placed stays as it is.

**Upgrading** is `tugg upgrade`. It fetches this script from the website, compares the version in it with its own, and runs it if they differ. Then it starts the coordinator with the new program, and what runs on workers goes on. The command that installs tugg does the same. uv upgrades itself in this way too (read in December 2026).

- A program that the script has not placed, such as one built from source, is not replaced.
- tugg does not look for new versions by itself, because it talks only to the machines its user names.
- How fast each worker is gets measured once more when it is used the next time, since two versions may measure differently.

Whoever installs for the first time trusts the place the script came from. Rustup, uv, Tailscale and Homebrew are installed in the same way.

## How it is built

[release.yml](../../.github/workflows/release.yml) runs on a tag `v*`:

1. a look whether [ci.yml](../../.github/workflows/ci.yml), which checks on Linux and macOS, has passed on this commit on `main`; without that, nothing is published;
2. `make release`, whose program must say the tag's version;
3. the attestations, and then the release itself;
4. the website, [tugg.gotry.io](https://tugg.gotry.io), with the install script of this version.

Every file has an [artifact attestation](https://docs.github.com/en/actions/concepts/security/artifact-attestations): a statement, signed through Sigstore with the run's own short-lived identity, that this repository's workflow made it from that commit. There is no key to keep, lose or renew. `gh attestation verify <file> --repo gotry-io/tugg` checks it.

The programs for macOS are not notarized. macOS asks for that only when a web browser has downloaded a file.

A job has the permissions it needs and no other. The only secret is the website's key, which only runs of `v*` tags get. The tags cannot be moved, and only the owner makes them.

## Making a release

1. Give the version its section in `CHANGELOG.md`, with the date, and commit.
2. When CI has passed on that commit: `git tag -s v0.1.0 -m "tugg 0.1.0"`, and push the tag.
3. When the workflow has ended, install it with the command above and run a task.

A tag whose run failed stays without a release, because tags cannot be moved. After the fix, the changes come out as the next version.
