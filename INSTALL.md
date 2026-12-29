# Install suave-connect

Written for an assistant that installs suave-connect for its user. It works the same by hand.

Follow the one section that fits. Keep every other setting the user has. If a step fails, say what failed instead of
looking for another way around it.

## Claude Code

```sh
claude plugin marketplace add sp1r1t/suave-connect
claude plugin install suave-connect@suave
```

In a session that is already open, the user runs `/reload-plugins`. On Windows, Claude Code needs Git Bash to start the
plugin.

## Codex

On Linux and macOS:

```sh
codex plugin marketplace add sp1r1t/suave-connect
codex plugin add suave-connect@suave
```

suave-connect is there in the next session. On Windows, or when `codex plugin` does not exist, follow
[Any other assistant](#any-other-assistant). The command that adds the program is
`codex mcp add suave -- /path/to/the/program`.

## Cursor

Follow [Any other assistant](#any-other-assistant). The configuration is `~/.cursor/mcp.json`.

## Any other assistant

This needs an assistant that runs on the user's computer and supports MCP servers started with a command (stdio). A chat
in the browser cannot use suave-connect.

1. From the [latest release](https://github.com/sp1r1t/suave-connect/releases/latest), download `SHA256SUMS` and the
   program for this system and processor: `suave-connect-linux-amd64`, `-linux-arm64`, `-darwin-amd64`, `-darwin-arm64`
   (macOS is `darwin`), `-windows-amd64.exe` or `-windows-arm64.exe`.
2. Compare the program's SHA-256 checksum with its line in `SHA256SUMS`. If they differ, delete the program and stop.
3. Put the program in a folder where it can stay, such as `~/.local/bin`. On Linux and macOS, make it executable.
4. Add it to the assistant's configuration as a server named `suave`, with the full path and no arguments. If the file
   exists, add the entry to it. Many assistants take this form:

   ```json
   {
     "mcpServers": {
       "suave": { "command": "/full/path/to/suave-connect-linux-amd64" }
     }
   }
   ```

To update it later, do the same with the new release.

## When it is installed

Tell the user what was changed and whether the assistant has to be restarted.

If the user already gave you the address and the code of their phone, connect with suave-connect's tools. If you only have
those after a restart, ask the user to give you the same sentence again then. Do not start the program yourself instead.

Otherwise, tell the user how to go on, and do not connect to a phone before they have given you that sentence:

> In Suave on your phone, open **Connect an assistant**, switch on **Let an assistant connect** and **Home network**, tap
> **Add a computer**, and give me the sentence you see there.
