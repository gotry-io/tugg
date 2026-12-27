# Engines

An engine runs attempts on a worker. tugg knows engines through the operations below and nothing else. Docker is the one there is.

## Operations

| Operation | What it does |
|---|---|
| `Describe` | Processor architecture, processors and memory available to containers |
| `Resolve` | Finds the checksum an image's tag stands for, makes sure the worker has that image, and says as which user its commands run |
| `Import` | Makes an environment that holds one executable, the runner |
| `Talk` | Starts a short container and connects to its input and output, for sending and receiving files |
| `Begin` | Starts an attempt: environment, command, limits, network, volumes. It goes on without a connection. The command starts as root, and the runner changes to the image's user |
| `Follow` | The log from a given position, then that the attempt has ended |
| `Keep` | Makes an environment out of an ended attempt, without its volumes |
| `End` | Ends an attempt by force |
| `List` | What tugg has placed on this worker |
| `Remove` | Deletes one of these |

Copying files, time limits and judging how a command ended are not here. The [runner](runner.md) does them the same way with every engine.

An environment is made by running a command and keeping what it leaves. There is no operation for a Dockerfile. Running and keeping is what containers, virtual machines and sandboxes have in common, and installing gets the same limits, logs and recovery as every other step.

## What every engine has to hold

These are tests in `internal/engine/enginetest`. An engine that does not pass them all is not used. They run with the real runner. `make check` tests all but the shutdown and the power cut. `make inside` tests those, and all the others once more, with an engine inside a container: a new installation, which can store images in another way than the one on your machine. That is as close as it gets without pulling a plug: what the kernel had not yet written to the disk is not lost.

1. An attempt that did not run to its end leaves no record of an ending, whether tugg ended it, the engine was shut down or the power failed.
2. A record that exists survives all of these.
3. `Begin` twice for one attempt gives one attempt. If somebody removed its container or its volume, beginning it once more does not run the command again: with the volume the runner sees that it has started, and in an empty volume it finds no step and records nothing.
4. An attempt goes on without a connection. Afterwards its log is complete, without gaps or repeats.
5. The runner starts in every image, also in one without a shell, and can read how often the memory limit ended a process.
6. Files arrive with their contents and executable bits, and are newer than everything in the environment.
7. The runner can see every packet that leaves the container, and none that stays inside. With the network turned off, none leaves.
8. The attempt sees no files of the machine, and not the engine's socket. The project's store is read-only for it.
9. What `Keep` makes contains all files the attempt left, and starting from it twice gives two separate copies.
10. `List` finds everything tugg has placed, and after `Remove` it is gone. It says so of an environment from which nothing can begin any more, such as an image whose name somebody took away. An environment can be removed before those that were made from it, and they still work.

## What does not cross the boundary

Names of containers and images, the engine's own codes and its error texts stay inside an engine. An error text can be shown to a person; no decision depends on it. Identities, records, the API and `tugg.toml` contain no engine.

## Docker

- The engine's socket is forwarded over SSH. Docker's own command does something similar for `ssh://` addresses, but needs the `docker` command in the worker's search path; forwarding needs only the socket.
- An image is fetched by its checksum, so the tags the machine's owner uses stay as they are. tugg gives it a name of its own, and removes the image with it if the owner has not named it too.
- After a broken connection, the log is read again from a minute before its newest entry, and the entries seen are counted off (rule 4). The two outputs of a command are written down side by side, so the times in a log are not quite in order.
- `Keep` is a commit. It does not contain directories that the base image declares as volumes, such as the data directory of a database image.
- cgroup version 2 is needed, which every current Linux distribution has.
- Steps get a quarter of the usual claim on processors, so that the owner's containers come first.

It passes all tests with Docker 29.10.2, December 2026.

## Other engines

From their documentation and source in December 2026. None of it has been tried.

| Engine | Fits | To be solved |
|---|---|---|
| Podman 6.2 | Offers Docker's API for create, start, wait, logs and commit | Whether it passes the tests |
| Apple `container` 1.8 | Create, logs, commit, limits, labels, volumes | Memory a task has freed is not returned to macOS |
| microsandbox 0.8 | Running without its client, memory limits, snapshots | Logs, and a store shared between sandboxes |
| Kubernetes | Running, limits, logs | No operation to keep a container as an image, so environments have to be made elsewhere |
