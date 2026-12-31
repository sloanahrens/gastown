# Formula Resolution

> Where formulas live and how they are found.

## One engine

bd is the one formula engine: it parses, resolves and cooks every formula. gt
resolves none. It renders the step tree `bd cook` returns, cooked in the rig's
directory with `GT_ROOT` set, so prime finds exactly the file pour does.

## Search order

1. The rig's beads directory
2. The checkout
3. `~/.beads`
4. `$GT_ROOT/.beads/formulas`

## Formulas shipped with gt

The formulas in `internal/formula/formulas/` are embedded in the gt binary.
`gt formula sync` writes them into `$GT_ROOT/.beads/formulas` and records each
file's hash in `.installed.json`. The binary is canonical: a copy edited by hand
is replaced and named. Customize a step through an overlay
(`gt formula overlay --help`) or change the formula in gastown source.

## Commands

- `gt formula list` and `gt formula show <name>` read formulas.
- `gt formula run` runs one.
- `gt formula create <name>` writes a starter file in `.beads/formulas/`.
- `gt formula sync` updates the town's copies from the binary.

## Related

- [Molecules](../concepts/molecules.md): the formula to molecule lifecycle
