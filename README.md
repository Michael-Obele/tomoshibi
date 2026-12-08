<p align="center">
  <img src="./banner.svg" alt="Tomoshibi: lamp light banner with paper lantern and Japanese characters" width="100%" />
</p>

<p align="center">
  <a href="https://opensource.org/licenses/MIT"><img src="https://img.shields.io/badge/License-MIT-yellow.svg" alt="MIT License"/></a>
  <a href="https://go.dev"><img src="https://img.shields.io/badge/Go-1.25%2B-00ADD8?logo=go&logoColor=white" alt="Go 1.25+"/></a>
  <a href="https://bun.sh"><img src="https://img.shields.io/badge/Bun-1.4%2B-f9f1e1?logo=bun" alt="Bun"/></a>
  <a href="https://svelte.dev"><img src="https://img.shields.io/badge/Svelte-5-ff3e00?logo=svelte&logoColor=white" alt="Svelte 5"/></a>
  <a href="https://www.npmjs.com/package/tomoshi"><img src="https://img.shields.io/npm/v/tomoshi?label=tomoshi&color=cb0000" alt="npm version"/></a>
  <a href="https://github.com/Michael-Obele/tomoshibi/actions/workflows/ci.yml"><img src="https://github.com/Michael-Obele/tomoshibi/actions/workflows/ci.yml/badge.svg" alt="CI"/></a>
  <a href="https://github.com/Michael-Obele/tomoshibi"><img src="https://img.shields.io/github/stars/Michael-Obele/tomoshibi?style=social" alt="GitHub stars"/></a>
</p>

<h1 align="center">Tomoshibi <span style="font-weight:400">灯火</span></h1>

<p align="center"><em>lamp light: self-hosted search and scraping for AI agents</em><br/>
Turn any site into LLM-ready markdown. One binary, $5/mo. Formerly <a href="https://github.com/Michael-Obele/cinder">Cinder</a>, now the <code>tomoshi</code> CLI.</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#packages">Packages</a> ·
  <a href="#compared-to-firecrawl-and-exa">Comparison</a> ·
  <a href="#documentation">Documentation</a> ·
  <a href="./CONTRIBUTING.md">Contributing</a>
</p>

---

## Why Tomoshibi

Tomoshibi is a self-hosted alternative to Firecrawl and Exa. It runs as one Go binary:

- **You pay for the box, not the requests.** One binary on hobby-tier RAM, with no per-scrape bill and no rate limits.
- **Fast by default.** A shared browser allocator, recycled tabs, and a gzip Redis cache. Static pages land around 200 ms.
- **Smart mode.** Colly scrapes static HTML first, and Chromedp renders JavaScript only when the page needs it.
- **It can use your browser.** Install the bridge extension and Tomoshibi gets your own signed-in session for sites that block bots.
- **One process.** The Gin API and the Asynq worker run in a single monolith.

## Quick start

```bash
git clone https://github.com/Michael-Obele/tomoshibi.git && cd tomoshibi
docker compose up -d                # api on 7431, redis on 7434
curl http://localhost:7431/health   # {"status":"ok","service":"tomoshibi"}
```

Ports `7431`–`7435` stay clear of the usual 3000/8000/8080 crowd. SearXNG is an opt-in compose profile.

### Scrape your first page

```bash
curl -X POST http://localhost:7431/v1/scrape \
  -H "Content-Type: application/json" \
  -d '{"url": "https://example.com"}'
```

```json
{
  "url": "https://example.com",
  "markdown": "# Example Domain\n\n...",
  "metadata": { "title": "Example Domain" }
}
```

`mode` is optional. `smart` (the default) tries static first, then renders JS. `static` skips JS. `dynamic` always renders.

### Other ways to run

```bash
go run ./packages/api/cmd/api      # from source (Go 1.25+, Chromium on PATH)
bun --cwd packages/web dev         # web playground on :5173
npx -y tomoshi                    # MCP server for agents (config below)

docker pull michaelobele/tomoshibi     # all-in-one
docker pull michaelobele/tomoshibi-api # api only
```

Per-package compose files, image tags, and the web build-arg gotcha: [CONTRIBUTING.md](./CONTRIBUTING.md#running-the-stack).

## Packages

Each package has its own README with the detail. This file is the map.

| Package           | What it is                                                                                                                | Read                                                                   |
| ----------------- | ------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------------------- |
| **api**           | Go scraping and search API. Gin, Colly, Chromedp, 21 native search engines, embedded Asynq worker. Port 7431              | [packages/api/README.md](./packages/api/README.md)                     |
| **mcp**           | MCP server with 4 resource-oriented tools over the API. npm [`tomoshi`](https://www.npmjs.com/package/tomoshi). Port 7433 | [packages/mcp/README.md](./packages/mcp/README.md)                     |
| **web**           | Svelte 5 playground for scrape, crawl, and search. Port 7432                                                              | [packages/web/README.md](./packages/web/README.md)                     |
| **bridge**        | Browser extension that lets Tomoshibi use your signed-in session. PolyForm Noncommercial, not MIT                         | [packages/bridge/README.md](./packages/bridge/README.md)               |
| **zed-extension** | Runs the `tomoshi` MCP server inside Zed's agent panel                                                                    | [packages/zed-extension/README.md](./packages/zed-extension/README.md) |

### Use it from an agent (MCP)

```jsonc
// .vscode/mcp.json or Claude config
{
  "mcpServers": {
    "tomoshi": {
      "command": "npx",
      "args": ["-y", "tomoshi"],
      "env": {
        "TOMOSHI_API_URL": "http://localhost:7431",
        // set search keys HERE, not in the backend .env:
        "BRAVE_SEARCH_API_KEY": "BSB-...", // or SERPER_API_KEY / TAVILY_API_KEY
      },
    },
  },
}
```

Four tools: `tomoshi_extract`, `tomoshi_discover`, `tomoshi_monitor`, `tomoshi_control`. Full reference: [packages/mcp/README.md](./packages/mcp/README.md).

## Compared to Firecrawl and Exa

Measured on one machine against live local instances (2026-08-30). Exa numbers are its published free-tier limits.

| Metric            | Tomoshibi     | Firecrawl (self-hosted) | Exa                    |
| ----------------- | ------------- | ----------------------- | ---------------------- |
| Search throughput | **560 req/s** | 1.9 req/s               | rate-limited free tier |
| Search p50        | **11 ms**     | 5.4 s                   | n/a (paid)             |
| Docker image      | **~1.79 GB**  | ~7.26 GB                | hosted                 |
| Running RAM       | **~317 MiB**  | ~4.1 GiB                | hosted                 |

That is roughly 300x the search throughput and 500x lower p50 than self-hosted Firecrawl, at $0. The stack is 4x lighter and uses 13x less RAM, so it fits a 512 MB Fly.io box or a $5 Hetzner. Exa still wins on semantic search and search highlights. Both are on the roadmap.

Full feature matrix, methodology, and the commands to reproduce: [docs/SEARCH_COMPARISON.md](./docs/SEARCH_COMPARISON.md). Exa parity notes: [docs/EXA_PARITY.md](./docs/EXA_PARITY.md).

## Documentation

| Read this                                             | For                                |
| ----------------------------------------------------- | ---------------------------------- |
| [API reference](./docs/guides/API_REFERENCE.md)       | Endpoints, parameters, error codes |
| [Architecture](./docs/guides/ARCHITECTURE.md)         | How the pieces fit together        |
| [Code walkthrough](./docs/guides/CODE_WALKTHROUGH.md) | A tour of the codebase             |
| [Docs index](./docs/guides/INDEX.md)                  | Every guide in one place           |
| [Glossary](./GLOSSARY.md)                             | Project terms                      |
| [Design](./DESIGN.md)                                 | Design notes                       |
| [ADRs](./docs/adr)                                    | Why decisions were made            |
| [Contributing](./CONTRIBUTING.md)                     | Dev setup, tests, release flow     |

## Agent skills

An installable skill for AI coding agents. [skills.sh](https://skills.sh) and the [`skills` CLI](https://github.com/vercel-labs/skills) index it.

```bash
npx skills add Michael-Obele/tomoshibi -g   # all projects
npx skills add Michael-Obele/tomoshibi      # this project only
```

Source: [`skills/tomoshibi`](./skills/tomoshibi).

## Name

**Tomoshibi** (灯火, ともしび) is Japanese for lamp light, the glow of a paper lantern. Search as illumination. Short alias: **tomoshi** (灯). Formerly **Cinder**, which was the wrong metaphor and collided with two unrelated projects.

## License

MIT. See [LICENSE](./LICENSE).

One exception, by directory: [`packages/bridge/`](./packages/bridge) is PolyForm Noncommercial 1.0.0 ([its LICENSE](./packages/bridge/LICENSE)). Read it, run it, fork it for yourself; do not sell it. Everything else is MIT.
