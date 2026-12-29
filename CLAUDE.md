# CLAUDE.md

tugg runs tasks on the machines its user owns and says how they ended. People and programs act on that answer: they merge, release and deploy because a check passed. Every rule below follows from that: **a result is what really happened, and what is not certain is said to be so.**

- What tugg is and for whom: [docs/vision.md](docs/vision.md). How it is built: [docs/architecture.md](docs/architecture.md). Details: [docs/design/](docs/design/README.md). What is done and what is next: [docs/roadmap.md](docs/roadmap.md). Reasons: [docs/adr/](docs/adr/README.md).
- The implementation matches the design. To change the design, change the documents first, in the same change, with the owner's agreement. A feature without a design document gets one first, and a decision with a lasting effect gets an ADR.
- **Research before deciding:** before deciding how something works, find out how comparable tools do it (HTCondor, Bazel's remote execution, Dagger, then others) from their documentation or source, naming the version or date. Never copy or translate code under a copyleft license.
- The local `private/` directory (not in Git) holds notes on deployments, drafts and decisions; read `private/decision-log.md` first. Never commit it, and never refer to it from code or public documents.

## Hard rules

Breaking any of these needs the owner's explicit consent.

1. **Never a false success.** A step succeeded when it ran to its end with exit code 0 within its limits, or when an identical step did, and then the answer names that run. A lost machine, a missing record or a checksum that does not match is never a success.
2. **Undeclared input is absent.** A step sees only the files it declares. What it does not declare makes it fail, not reuse an old result.
3. **One result per step.** Attempts are numbered, and only the latest one's result is accepted. A machine that wakes up with an old attempt cannot hand it in.
4. **Tasks run in containers** with a memory limit, without the owner's files or the container engine's socket ([ADR 0001](docs/adr/0001-tasks-run-in-linux-containers.md)). What needs macOS runs in the system's sandbox under an account of its own, with its memory watched, or in a virtual machine ([ADR 0009](docs/adr/0009-macos-commands-run-in-the-systems-sandbox.md), [ADR 0008](docs/adr/0008-virtual-machines-for-what-containers-cannot-do.md)).
5. **The machine's owner comes first.** Tasks stay within what the owner allows, and services on the machine keep running.
6. **Secrets stay out** of environments, identities, logs, records and this repository. A task gets the ones it declares, only while it runs.
7. **What may act on the outside world is not repeated by itself.** A step that used the network, or may have, is run again automatically only when it is declared repeatable, and its result is not used again.
8. **Everything has a bound:** time, size, count, history. Reaching one is reported.
9. **The engine can be replaced.** Only its own package knows Docker. Identities, records, the API and `tugg.toml` contain nothing of an engine, and every engine passes the same tests ([docs/design/engines.md](docs/design/engines.md)).
10. **No telemetry.** tugg talks to the machines its user names. Only `tugg upgrade` asks tugg's website, and only for the latest version.

## How to write

Applies to code, comments, tests and documents.

- **English everywhere in the repository,** plain and neutral, one version only.
- **Describe the present positively.** Negative sentences are for guarding a rule, or where a reader would expect the opposite.
- **Write only for states that occur** (YAGNI). What is removed is deleted, without compatibility layers or notices.
- **Each piece of knowledge has one source.** Elsewhere there is a summary and a link. DRY applies to knowledge, not to code that merely looks alike.
- **History belongs to Git.** Documents, comments and tests do not say "no longer", "used to" or when something changed.
- **Comments say why,** or what a reader cannot see from the code.
- **Nothing specific to one deployment or machine:** no host names, addresses, paths, accounts, tokens or names of private projects, in generated files and commit messages either. Whatever is pushed is public for good. Examples use `example.com`.

## Handling problems

Understand a problem before changing anything: whether it is one, why it happens, what else shares the cause. Then fix the cause once for the whole class, not the case that was seen. A bug fix starts with a test that reproduces it.

## Commands

```bash
tugg make check   # the usual check: format, vet, staticcheck and all tests that need no Docker, on one of your machines
make check        # the same on this machine, with its Docker
make random       # five minutes of harm at random moments; make check has some seconds of it
make inside       # all tests of an engine, a shutdown and a power cut, with a Docker in a container that has all rights
make release VERSION=0.1.0 BASE=https://tugg.example.com   # the archives and the install script, in dist/
```

Where Docker Hub cannot be reached, `TUGG_TEST_IMAGE`, `TUGG_TEST_DOCKER_IMAGE` and `TUGG_TEST_REGISTRY_IMAGE` name the images elsewhere. `TUGG_TEST_THROUGH` lets the tests of the Docker engine use the Docker of another machine: `"ssh nas.example.com sudo -n docker system dial-stdio"`. `TUGG_TEST_MAC=tugg@mac.example.com` names the account of a Mac on which the tests of the sandbox run; they empty its home directory. `TUGG_TEST_MACHINES` names a Mac and its prepared system for the tests of machines with macOS, and `TUGG_TEST_PREPARE` one and an installer of macOS for the test that prepares it ([docs/design/macos-machines.md](docs/design/macos-machines.md#in-the-terms-of-an-engine)). The check ends with a list of the tests that were skipped and why; report it. Before a commit, all of them have to have run somewhere.

## Working with the owner

- The owner does not review code. Explain in plain Chinese what changed, why and how it was verified; say what was not verified.
- Commits, pushes, publishing, accounts, payments and changes to machines in use are the owner's decision: ask first.

## Commits

- `type(scope): description` in English. Types: `feat`, `fix`, `refactor`, `perf`, `test`, `docs`, `build`, `ci`, `chore`.
- One commit does one thing, with its tests and documents.
