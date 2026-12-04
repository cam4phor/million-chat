# million-chat

Comment-to-DM automation for Instagram reels: a person comments on a reel, gets a DM, taps a button, and gets the link. Built in Go on Postgres and River.

**Status:** design frozen, build not started. The design is in [docs/design.md](docs/design.md); the 34 scenarios in §8.9 are the first test suite.

## Contributing

We recommend [repowise](https://github.com/repowise-dev/repowise) for code search and repository docs. The index is generated per clone and not committed; only `.repowise/config.yaml` is shared.

```sh
pip install repowise
repowise init --no-prose   # build the index; no model or API key needed
repowise hook install      # re-sync the index after every commit
```

`.mcp.json` starts the repowise MCP server for Claude Code, Codex or Cursor in this folder.
