# Design

Stage 1 in detail, and how work will be assigned to several machines. Where a summary elsewhere differs, these documents are right.

| Document | Contents |
|---|---|
| [project-file.md](project-file.md) | `tugg.toml` and the commands |
| [steps.md](steps.md) | What a step is, its identity, its files and its environment, and when it is skipped |
| [attempts.md](attempts.md) | How a step is run, how it can end, and what happens after an interruption |
| [runner.md](runner.md) | The program inside the container: files, the time limit, the ending |
| [assignment.md](assignment.md) | Which step runs where and when: resources, speed, load, caches |
| [engines.md](engines.md) | What tugg asks of a container engine |

## Left out of stage 1

- Secrets for steps, and private registries
- Several workers, and splitting a step; what choosing between them needs is recorded already
- Commands that need macOS
- Building images inside a step
