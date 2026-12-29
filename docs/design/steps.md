# Steps

A step is a command, the files it reads and the environment it runs in.

## Identity

The identity is a SHA-256 checksum over:

- the version of this list;
- the command, and the settings that change what it does: `git`, `outputs`;
- the path, kind, executable bit and content of every input, sorted by path, including the outputs of steps it needs;
- the identity of the environment.

It does not contain the worker, the engine, the memory limit or the time.

## Skipping

A step is skipped when a step with the same identity succeeded, its files are still stored and their checksums match. The answer names that run and its time.

- Only a success is used again. A failure runs again, since its cause may have been chance.
- A step that used the network is run again each time, since what it fetched is not part of its identity. The runner [watches for this](runner.md#watching-the-network), and tugg names what was asked for.
- Tests that read the clock can give another result on another day. An option runs a step all the same.

A whole command is not skipped, also when no file has changed. Somebody who types it expects it to run, and between two runs there is nearly always a change. What makes the next run fast is that it finds its environment and its [caches](#caches). Skipping is for the steps of a command, of which most are not touched by a change; it comes with [them](../roadmap.md).

## Undeclared files

A step gets the files it declares and no others. A command that reads something it did not declare fails, or behaves as if the file did not exist. This is how a forgotten input is noticed, instead of an old result being used after that file changed.

Turborepo computes its identity from declared inputs and runs in the project's own directory, so a forgotten input is not noticed there. Bazel runs actions in a sandbox that holds declared inputs only. tugg does the latter.

A tool that ignores a missing file without a word hides a forgotten input. Describing a command as steps is therefore checked once: `tugg check-steps` runs it whole and as steps, and compares how they end.

## Files

- Files are placed in `/work`, the same path everywhere, because tools write absolute paths into what they install.
- **All files get the time at which they are placed, the same for all.** Go's test cache and make compare times. With a fixed time for all files, Go 1.27 answered `ok (cached)` for a test whose data file had changed at the same length. With the time of placing, everything counts as new, and a cache can only cost time. Since no file of the project is newer than another, make does not rebuild one that is in the repository because it happened to be written first.
- A worker keeps the files it has received, and only the missing ones are sent ([runner.md](runner.md#files)).

## Environment

An environment is a base image, then the `install` commands in order. Each command starts from what the one before left, together with the files it names, and what it leaves is kept.

- The identity of each stage is a checksum over the identity before it, the command and the content of its files. A changed lock file repeats the command that reads it and those after it.
- A registry that does not answer is asked again for about a minute, with growing pauses. If another worker can run the task, it goes there after a few seconds instead ([assignment.md](assignment.md#several-machines-for-one-task)). A task that cannot get its image anywhere has not failed: tugg says that the registry could not be reached, and ends with 125. Docker asks the mirrors set in its own configuration first, for tags as well as for images; BuildKit repeats such requests in the same way. (Source of both, read in December 2026.)
- The image's tag is resolved to a checksum once, and kept until you ask for a new one with `tugg run --refresh-image`. The identity contains the checksum and the processor architecture.
- **An image that needs a login** is fetched with the one that `docker login` or `podman login` has left on the coordinator's computer, in `~/.docker/config.json` or `~/.config/containers/auth.json`, also through a credential helper. tugg reads it each time it asks a registry, and sends it to the worker's engine for this one request. When that fails, tugg asks again without a login, so an old one keeps no public image from you. It is in no record, log or identity, and tasks do not see it. Only the registry of the image gets it. GitLab Runner reads the same file. (Documentation, read in December 2026.) An image that is on a worker can be used by whoever may use its engine.
- Installing runs like any other step: with a memory limit, a time limit, a log and a record of its ending. Without that record nothing is kept.
- An environment is a cache. It can be deleted at any time and is made again. All projects with the same recipe use the same one. How much a worker keeps, and what goes first, is in [keeping.md](keeping.md). The coordinator notes each one before it is made, so one that a failure left behind is removed too.

The same identity means the same recipe. Whether two machines end up with the same bytes depends on the recipe: a lock file fixes versions, `apt-get install` without versions does not.

## Caches

A cache is a directory that is kept between steps, on each worker. Unless it is shared, it belongs to one project, and to one of its [environments](project-file.md#several-environments). It holds downloads, compiled parts and what a tool remembers of the last run. A step must give the same result when it is empty. Work returns to a worker that has it, as far as [the estimate](assignment.md#choosing-a-machine) says that this is faster.

Measured in December 2026 with the type check of a Python project of 971 files, on a laptop: 29 seconds with an empty `.mypy_cache`, 2.4 with the one of the last run and one changed file.

| Kind | Used by | For |
|---|---|---|
| With a full path, outside the project | Several steps at the same time | Caches that expect this |
| Shared | The same, from several projects | Downloads that are found by content, such as those of uv, npm and pnpm |
| Below the project's directory | One step at a time | What a tool keeps next to the files, such as `.mypy_cache`, `.ruff_cache`, `.pytest_cache` |

**One step at a time.** Steps of a project that run at the same time each get a copy of the directory of their own, which are numbered. A step gets the one it had last, if that is free, and otherwise the first that is. A script that reads a file there, changes it and writes it back is safe. GitLab Runner numbers its caches in the same way, by job slot; BuildKit has `sharing=private` for it.

**In another second.** Some tools take a file for unchanged when its size and its time are the same, and compare the time in whole seconds; mypy does, before it looks at the content. The files of two steps that get the same copy one after the other are therefore placed at least a second apart.

A tool that compares file times with those of its own results, such as Cargo with `target`, builds everything again each time, because all files are new. That is slow, and not wrong.
