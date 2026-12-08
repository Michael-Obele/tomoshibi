# Tomoshibi MCP for Zed

This extension connects Zed's Agent Panel to the **tomoshi** MCP server, which turns any site into LLM-ready markdown and searches the web through your own Tomoshibi API.

## Before you start

You need a running Tomoshibi API. The quickest way is Docker:

```bash
git clone https://github.com/Michael-Obele/tomoshibi.git
cd tomoshibi
docker compose up -d
```

That serves the API on `http://localhost:7431`. If your API runs somewhere else, set `api_url` in the extension settings.

## Settings

| Setting | What it is |
| --- | --- |
| `api_url` | Base URL of the Tomoshibi API. Default `http://localhost:7431`. |
| `api_key` | Only needed when the API is started with `API_KEYS` set. |
| `forward_env` | Comma list of env var names to forward to the backend (for example `BRAVE_SEARCH_API_KEY`), or `false` to disable forwarding. |

The extension installs the `tomoshi` npm package for you on first use.
