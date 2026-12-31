# Formula Resolution Architecture

bd is the one formula engine. gt resolves no formula: it renders the step tree
`bd cook` returns, cooked in the rig's directory with `GT_ROOT` set, so prime
finds exactly the file a pour does.

## Search order

bd looks in this order and takes the first match:

1. the rig's beads directory;
2. the checkout;
3. `~/.beads`;
4. `$GT_ROOT/.beads/formulas`, which gt syncs from the formulas embedded in the
   binary (`gt formula sync`).

## Commands

`gt formula` has `create`, `list`, `overlay`, `run`, `show` and `sync`; run
`gt formula <command> --help` for each. Per-formula step overrides are
overlays ([directives-and-overlays.md](directives-and-overlays.md)).

## Related Documents

- [Molecules](../concepts/molecules.md): the formula, proto and molecule
  lifecycle
