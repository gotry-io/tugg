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
- Tests that read the clock can give another result on another day. `--again` runs them.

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
- A registry that does not answer is asked again for about a minute, with growing pauses. A task that cannot get its image has not failed: tugg says that the registry could not be reached, and ends with 125. Docker asks the mirrors set in its own configuration first, for tags as well as for images; BuildKit repeats such requests in the same way. (Source of both, read in December 2026.)
- The image's tag is resolved to a checksum once, and kept until you ask for a new one with `tugg run --refresh-image`. The identity contains the checksum and the processor architecture.
- Installing runs like any other step: with a memory limit, a time limit, a log and a record of its ending. Without that record nothing is kept.
- An environment is a cache. It can be deleted at any time and is made again. A worker keeps the 30 used last, and none that was unused for two weeks. The coordinator notes each one before it is made, so one that a failure left behind is removed too.

The same identity means the same recipe. Whether two machines end up with the same bytes depends on the recipe: a lock file fixes versions, `apt-get install` without versions does not.

## Compiler caches

`caches` names directories that are kept between steps. They hold downloads and compiled parts, and a step must give the same result when they are empty. Steps that run at the same time write to the same directory. The tools named below expect that; a script that reads a file there, changes it and writes it back loses what another one wrote meanwhile.

Caches that look things up by content are safe: Go's build cache, the downloads of uv, pnpm and Cargo, sccache. A directory where a tool compares file times, such as Cargo's `target`, is not meant for this.
