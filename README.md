# tugg

> Several small tugboats move a ship that none of them could move alone. tugg does that with your computers: you hand it a task, and the machines you own do it together.

```bash
tugg make check   # the command you already use, on a machine that has room for it
```

- **Your commands stay as they are.** Put one word in front. There are no build files to rewrite.
- **The same everywhere.** A task runs in a container made from your project's image, tools and lock files, so it does not depend on what a machine happens to have installed.
- **Nothing is done twice.** When nothing a task reads has changed, you get the result it had, and tugg says so.
- **Interruptions are normal.** A laptop closes, a connection drops, a machine restarts. What was finished stays finished.
- **Never a false success.** A result that is not certain is reported as such.

Status: **being designed**. There is nothing to install yet; the list above is what the first version is for. See the [vision](docs/vision.md) and the [roadmap](docs/roadmap.md).

A [GoTry](https://gotry.io) project, licensed under [Apache-2.0](LICENSE).
