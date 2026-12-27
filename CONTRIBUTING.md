# Contributing to tugg

Thanks for your interest. People merge and release because tugg told them that a check passed, so changes are designed before they are built, and the rules in [CLAUDE.md](CLAUDE.md) apply to every contribution, whoever or whatever writes it.

## Before you start

- **Bugs:** open an issue with what its form asks for.
- **Security issues:** do not open a public issue; see [SECURITY.md](SECURITY.md).
- **Features and design changes:** open an issue first, so that we agree on the design before you write code. [docs/vision.md](docs/vision.md) says what tugg is for, and what it will not do.

## Development

You need Go, in the version `go.mod` names, and Docker for the tests of the engine.

```bash
make build  # ./tugg
make check  # what every change passes
```

A test that needs Docker says that it is skipped where there is none. [docs/architecture.md](docs/architecture.md#packages) says which package owns what.

## Pull requests

- One change per pull request, with tests for changed behavior and the documents it affects. A bug fix starts with a test that reproduces the bug.
- Commit messages: `type(scope): description`, with the types `feat`, `fix`, `refactor`, `perf`, `test`, `docs`, `build`, `ci` and `chore`.
- User-visible changes go under Unreleased in [CHANGELOG.md](CHANGELOG.md).
- A new dependency needs a reason and a permissive license compatible with Apache-2.0. Code under GPL, AGPL or LGPL cannot be accepted, nor can code translated from it.
- Everything in the repository is written in English, and names no real machine, address or person.

By contributing you agree that your contributions are licensed under the [Apache License 2.0](LICENSE).
