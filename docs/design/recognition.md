# Recognizing an environment

A project whose `tugg.toml` names no image, or which has none, gets its environment from the files it has for other reasons: the ones that name its languages, their versions and its dependencies.

```text
$ tugg go test ./...
tugg: The project's files ask for Go 1.27 (go.mod). To change that, let tugg init write it into a tugg.toml.
```

- An `image` in `tugg.toml` counts alone. Nothing is added to it.
- `install`, `caches` and `shared-caches` belong to an image that is named, so without one they are an error. The settings of commands and `on` do not need one.
- What is recognized is said before each task, with the file it comes from.
- **What is not clear is an error,** and the message names the file and the way out. tugg does not guess, because a check that passed with another version says nothing about the project's.
- `tugg init` writes the same environment into a `tugg.toml`, to be changed. `tugg init --local` does so [for you alone](project-file.md#a-file-of-your-own).

The command line does this, before it hands in the task. For the coordinator, a recognized environment is like a written one, with the same [identity](steps.md#environment).

## Which files are looked at

All files of the project in every directory, as they are on disk: those Git tracks, and new ones it does not ignore. Without a `tugg.toml`, the project is the Git repository. It has one environment, whichever directory a command is given in. A directory that needs another one gets a `tugg.toml` of its own.

Files below directories named `examples`, `fixtures`, `node_modules`, `testdata`, `third_party` or `vendor` are about something else and are left out.

## Languages and versions

| Language | Is there with | The version is in | Without a version |
|---|---|---|---|
| Go | `go.mod` | `go` and `toolchain` in `go.mod` and `go.work`; the highest | Newest 1 |
| Node.js | `package.json` | `.nvmrc`, `.node-version`; otherwise `engines.node` in `package.json` | 24 |
| Python | `pyproject.toml`, `requirements.txt` | `.python-version`; otherwise `requires-python` in `pyproject.toml` | 3.13 |
| Rust | `Cargo.toml` | `rust-toolchain.toml`, `rust-toolchain` | Newest 1 |
| Swift | `Package.swift`, `*.xcodeproj` | `.xcode-version`, which names the one of Xcode | The newest Xcode of the Mac |

- **A version file names the version.** Two that disagree are an error.
- **A range** such as `>=3.12,<3.14` gives the version of the last column if that is inside, and otherwise the one nearest to it. Several ranges have to have something in common.
- A version is as exact as the project writes it: `3.13` is the latest 3.13 at the time the image is fetched, and stays that until `--refresh-image`.
- `mise.toml` and `.tool-versions` count as version files for these languages. The other tools they list are not installed.

## The image

**One language:** its official image, `golang`, `node`, `python` or `rust`, in the variant with a compiler, make and Git.

**Several:** the [image of mise](https://mise.jdx.dev/mise-cookbook/docker.html), a Debian, on which a first command installs a compiler, make, Python 3 for tools, and the languages. mise brings Go, Node.js and Python, and rustup brings Rust, because it follows `rust-toolchain.toml`. The version of mise's image is a part of tugg, so it changes only with `tugg upgrade`.

**Swift** runs [on a Mac](macos.md), in the sandbox, and there is no image. This holds for a project in Swift alone: one with another language as well gets the image of that one, and [an environment of its own](project-file.md#several-environments) for what needs a Mac. SwiftPM opens a sandbox itself, which works only outside of tugg's. So `/usr/bin/sandbox-exec` [may run outside](macos.md#programs-outside-the-sandbox), and tugg says so with each command.

## Dependencies

| File | Command, in its directory | Shared cache |
|---|---|---|
| `uv.lock` | `pip install uv`, `uv sync --frozen --no-install-workspace` | uv's |
| `poetry.lock` | `pip install poetry`, `poetry install --no-root` | Poetry's downloads |
| `requirements.txt` | `pip install`, together with `requirements-dev.txt` and `requirements-test.txt` | pip's |
| `package-lock.json` | `npm ci` | npm's |
| `pnpm-lock.yaml` | `npm install -g pnpm`, `pnpm install --frozen-lockfile` | pnpm's store |
| `yarn.lock` | `yarn install --frozen-lockfile` | Yarn's |
| `Package.resolved` beside a `Package.swift` | `swift package resolve --force-resolved-versions` | SwiftPM's |
| `rust-toolchain.toml` | `rustup toolchain install --no-self-update`, for its components and targets | |

- Go and Cargo fetch what is missing when they run, into shared caches: the modules and compiled packages of Go, the registry of Cargo. `target` is a cache of the project.
- `.mypy_cache` is a cache of the project beside each lock file of Python.
- A command sees the lock file and what its tool reads with it: `package.json` files and the files that their install scripts name, `.npmrc`, `pnpm-workspace.yaml`, `patches/`. The environment is made again when one of them changes.
- pnpm has the version that `packageManager` names, and otherwise the latest 10. uv, if `required-version` is an exact one, has that. Other tools have the latest version at that moment.
- The project's own scripts, such as `prepare`, run as they do everywhere. One that reads other files of the project fails, and with it the environment. Leaving them out would give an environment that is not the project's, for example without its patches. `tugg init` writes the command down, and the missing files can be added to it.
- SwiftPM sees every `Package.swift` of the project, since packages name each other by their directories. One that needs a library which a script of the project builds first cannot be resolved beforehand, and needs a `tugg.toml`.
- `requirements.txt` counts only without a lock file, and only the one nearest to the top. Two in the same depth are an error.
- `yarn.lock` of Yarn 2 and later, `bun.lock`, `Pipfile.lock` and `pdm.lock` are not known, and are an error.
- A language without a lock file has nothing installed. tugg says so.

## Comparable tools

Read in December 2026.

- **Railpack** recognizes the four languages by the same files, reads versions from the same places, and installs them with mise. It makes an image to run a service with. Without a version it takes one of its own, and says which.
- **GitHub's setup actions** install one language each, with the version from a file that the workflow names, such as `go-version-file: go.mod`.
- **uv** takes the Python of `.python-version`, and otherwise one that `requires-python` allows.
- **HTCondor** leaves the image to the user, who names it with `container_image`.
