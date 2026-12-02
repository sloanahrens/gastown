# Gas Town

This repository runs a Gas Town, an orchestration layer that treats AI agent
work as structured data: the operator writes a piece of work down as a bead, a
crew of AI agents does it, and a small set of programs checks, merges and
publishes the result. Every action is attributed, every agent has a track
record, and every piece of work has provenance.

Read [docs/overview.md](docs/overview.md) first: it is the entry page for what
the town is and how a piece of work travels through it. Then read:

- [docs/architecture.md](docs/architecture.md): every moving part of the town,
  and the life of a piece of work from an idea to a published commit.
- [docs/INSTALLING.md](docs/INSTALLING.md): how to install Gas Town on a machine.
- [docs/reference.md](docs/reference.md): technical reference for commands,
  configuration and formulas.
- [docs/glossary.md](docs/glossary.md): the town's terms.

## Build

The Makefile defines the build commands:

```bash
make build      # build the gt binary and the plugin binaries
make presubmit  # lint, build the tree and test the packages a branch changed
make gate       # the full lint and test gate every landing passes
```

## Credit

This repository began as a fork of Gas Town by Steve Yegge,
https://github.com/steveyegge/gastown, and has since diverged.

## License

MIT License - see LICENSE file for details
