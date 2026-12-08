# Publishing tomoshi

How the MCP reaches Zed, VS Code and the registries they read. The artifacts are
already in the repo; the steps that need a credential or a public action are
marked **handover**.

## What exists now

| Artifact | Path | Status |
| --- | --- | --- |
| Registry manifest | `packages/mcp/server.json` | validates against `registry.modelcontextprotocol.io` |
| Registry ownership marker | `mcpName` in `packages/mcp/package.json` | in the tree, needs the next npm release |
| Zed MCP extension | `packages/zed-extension/` | compiles for `wasm32-wasip2` |
| VS Code install link | `packages/mcp/README.md` | `vscode:mcp/install?...` works today |
| Zed custom-server config | `packages/mcp/README.md` | `context_servers` snippet |

The registry name is `io.github.Michael-Obele/tomoshi`. It must match `mcpName`
exactly, and the npm package version in `server.json` must match what is on npm.

## 1. npm release (prerequisite)

The registry verifies package ownership by reading `mcpName` from the
**published** npm package. `1.2.3` is already on npm without it, so the next
release must carry it.

```bash
cd packages/mcp
bun run build
npm version patch          # or let the release workflow pick the version
npm publish --access public
```

**Handover:** needs npm authentication (`npm login`). Check with `npm whoami`.

## 2. Official MCP Registry

This is the canonical listing. VS Code and Zed both move toward reading it.

```bash
# install the publisher (linux amd64)
curl -fsSL "https://github.com/modelcontextprotocol/registry/releases/latest/download/mcp-publisher_linux_amd64.tar.gz" \
  | tar xz mcp-publisher && sudo mv mcp-publisher /usr/local/bin/

cd packages/mcp
mcp-publisher validate server.json
mcp-publisher login github    # device flow, GitHub account Michael-Obele
mcp-publisher publish
```

Then update `server.json` and `mcpName` together for every later version, and
publish a new version. Published metadata is immutable.

CI alternative: `.github/workflows/mcp-registry.yml` (manual dispatch) syncs
`server.json` to the package version, validates it, and publishes with GitHub
OIDC, no token. Run it once npm has the release.

Verify:

```bash
curl "registry.modelcontextprotocol.io/v0.1/servers?search=io.github.Michael-Obele/tomoshi"
```

**Handover:** `login github` opens a browser device flow. `publish` is public and
irreversible for that version.

## 3. GitHub MCP Registry (what VS Code's gallery reads)

VS Code's `@mcp` gallery and `code.visualstudio.com/mcp` point at
`github.com/mcp`. It is curated: an official-registry listing does not add you
by itself. Once step 2 is live and is the latest version:

- Post an onboarding request in
  [github/github-mcp-server discussion #1257](https://github.com/github/github-mcp-server/discussions/1257)
  with the registry name, version, package and transport, repository, licence,
  a one-line description and the registry curl output; or email
  partnerships@github.com.
- Later versions sync automatically once onboarded.

Verify:

```bash
curl "api.mcp.github.com/v0.1/servers?search=tomoshi"
```

**Handover:** the comment is public under your name. The text to post is the
table below.

| Field | Value |
| --- | --- |
| Registry name | `io.github.Michael-Obele/tomoshi` |
| Version | the current npm version (active, latest) |
| Package and transport | npm `tomoshi`, stdio |
| Repository | `github.com/Michael-Obele/tomoshibi` (MIT) |
| What it does | Web search and scraping MCP for your self-hosted Tomoshibi API: any site to LLM-ready markdown. |

## 4. VS Code

Nothing to publish for manual use. Once the registry listing exists, this link
resolves through the gallery:

```
vscode:mcp/by-name/io.github.Michael-Obele/tomoshi
```

The direct install link (`vscode:mcp/install?...`) works today without a listing
and is in the README.

## 5. Zed

Zed runs tomoshi today from `settings.json` (`context_servers`, see the
README). The extension in `packages/zed-extension` exists for local dev installs:

1. Open Zed, run `zed: extensions`, click **Install Dev Extension**, pick
   `packages/zed-extension`.
2. Add the server in Settings -> AI -> MCP Servers, or accept the extension's
   configuration modal.

Publishing it to Zed's extension store is **not possible right now**. Zed's
publishing prerequisites say MCP server extensions are being deprecated in
favour of the MCP registry and "new MCP extension submissions will not be
accepted at this time" (tracked in zed-industries/zed#59351). The registry
listing in step 2 is the Zed path; Zed will consume registry servers as the
migration lands. Do not open an extensions PR until that issue says otherwise.

