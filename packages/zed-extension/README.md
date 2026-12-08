# Tomoshibi MCP for Zed

A Zed extension that runs the [`tomoshi`](https://www.npmjs.com/package/tomoshi) MCP server in Zed's Agent Panel. It gives the agent web search, scraping, crawling and monitoring through your own Tomoshibi API.

## Development

Requirements: Rust via rustup (Zed compiles extensions to `wasm32-wasip2`).

1. Open Zed and run `zed: extensions`.
2. Click **Install Dev Extension** and choose this directory.
3. Open Settings -> AI -> MCP Servers and configure the Tomoshibi MCP entry (`api_url`, optional `api_key`).

`cargo check --target wasm32-wasip2` verifies it compiles without Zed.

## Publishing

See [`packages/mcp/PUBLISHING.md`](../mcp/PUBLISHING.md). Zed extensions are standalone git repos added as submodules to `zed-industries/extensions`.
