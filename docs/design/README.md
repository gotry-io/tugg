# Design

Stage 1 in detail. Where a summary elsewhere differs, these documents are right.

| Document | Contents |
|---|---|
| [project-file.md](project-file.md) | `tugg.toml` and the commands |
| [recognition.md](recognition.md) | The environment of a project that names none |
| [steps.md](steps.md) | What a step is, its identity, its files, its environment and its caches |
| [attempts.md](attempts.md) | How a step is run, how it can end, and what happens after an interruption |
| [keeping.md](keeping.md) | What stays on a machine, how much, and what is deleted first |
| [runner.md](runner.md) | The program inside the container: files, the time limit, the ending |
| [assignment.md](assignment.md) | Which command runs where and when: labels, resources, speed, load |
| [engines.md](engines.md) | What tugg asks of whatever runs a step: Docker, the sandbox of a Mac, or machines with macOS |
| [release.md](release.md) | What a release consists of, how it is made and installed |
| [macos.md](macos.md) | Commands that need macOS, in the sandbox of a Mac |
| [virtual-machines.md](virtual-machines.md) | Commands that start containers themselves, in virtual machines on a Mac |
| [macos-machines.md](macos-machines.md) | Commands that change macOS, in virtual machines with macOS |

## Left out of stage 1

- Secrets for steps
- Splitting a command into steps
- Commands that need macOS on an Intel processor, or somebody logged in at its screen
- Building images inside a step
