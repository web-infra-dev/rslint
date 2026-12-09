# Inspector Module

`internal/inspector` builds AST, Type, Symbol, Signature, and Flow inspection payloads for the Playground via `internal/api/server/ast_info.go` (`HandleGetAstInfo`). Exact request/response struct definitions and builder entry points live in [types.go](./types.go), [builder.go](./builder.go), and [helpers.go](./helpers.go).

## Non-Obvious Protocol Contracts

### Shallow vs Full Info (Lazy Loading)

- Top-level responses return **full** objects (`BuildNodeInfo`, `BuildTypeInfo`, `BuildSymbolInfo`, `BuildSignatureInfo`, `BuildFlowInfo`), while nested references (`parent`, `properties`, `declarations`, etc.) are returned as **shallow** stubs (`BuildShallow*`) carrying `pos`, `end`, `kind`, and optional `fileName`.
- When the Playground expands a shallow reference, it issues a follow-up `getAstInfo({ pos, end, kind, fileName })` request to materialize full info for that node.

### External File Handling

- Nodes from external files (such as `bundled:///libs/lib.dom.d.ts`) populate `fileName` on shallow/full info so the frontend can pass `fileName` back to `HandleGetAstInfo` to load that file and locate the node.
- Editor hover highlighting is disabled for external-file nodes because their positions belong to the external file rather than the active editor buffer.

### `Symbol` vs `Type.Symbol`

For an identifier such as `console`, the two symbols are intentionally distinct:

| View          | Source                              | Represents                                     |
| ------------- | ----------------------------------- | ---------------------------------------------- |
| Symbol panel  | `checker.GetSymbolAtLocation(node)` | Value binding (`declare var console: Console`) |
| `Type.Symbol` | `type.Symbol()`                     | Type declaration (`interface Console { ... }`) |
