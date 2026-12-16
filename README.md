# ArzDigital MCP server

Give an AI agent live crypto, Iranian exchange, gold and global market data from the [ArzDigital Data API](https://console.arzdigital.com/docs). This is the open-source [Model Context Protocol](https://modelcontextprotocol.io) server behind `https://api.arzdigital.com/mcp`: every operation of the API is one read-only tool.

You need an API key. Make one at [console.arzdigital.com/keys](https://console.arzdigital.com/keys).

## Use the hosted server

There is nothing to install. For Claude Code:

```bash
claude mcp add --transport http arzdigital https://api.arzdigital.com/mcp \
  --header "Authorization: Bearer YOUR_KEY"
```

Setup for Cursor, Codex, the Claude API and the OpenAI API is in the [MCP docs](https://console.arzdigital.com/docs/mcp).

## Run it yourself

With [Go](https://go.dev/dl/) 1.25 or later:

```bash
go install github.com/ArzDigitalLabs/arzdigital-api/cmd/arzdigital-mcp@latest
```

This puts `arzdigital-mcp` in `$(go env GOPATH)/bin`. If that folder is not in your `PATH`, use the full path below.

**Claude Code**

```bash
claude mcp add arzdigital --env ARZDIGITAL_API_KEY=YOUR_KEY -- arzdigital-mcp
```

**Cursor**, in `.cursor/mcp.json`:

```json
{
  "mcpServers": {
    "arzdigital": {
      "command": "arzdigital-mcp",
      "env": { "ARZDIGITAL_API_KEY": "YOUR_KEY" }
    }
  }
}
```

**Over HTTP**, for several users or a remote agent:

```bash
arzdigital-mcp -http 127.0.0.1:8083
```

It serves `http://127.0.0.1:8083/mcp`. Each caller sends their own key as `Authorization: Bearer <key>`; the server has none of its own and ignores `ARZDIGITAL_API_KEY`. It speaks plain HTTP, so put a TLS proxy in front before opening it to a network.

| Variable | Meaning |
|---|---|
| `ARZDIGITAL_API_KEY` | Your key. Required without `-http`. |
| `ARZDIGITAL_BASE_URL` | The API to call. Default `https://api.arzdigital.com`. |

`HTTPS_PROXY` and `NO_PROXY` are respected.

## Tools and costs

The tools cover assets, latest prices, charts, rankings, exchanges, trading pairs, networks, tags, wallets, gold platforms and global market numbers. The full list is in [`mcpserver/operations.json`](mcpserver/operations.json).

- A tool call is one ordinary API call with your key. It uses your plan's credits and limits, and each tool's description says what it costs.
- `getKeyInfo` is free and shows your balance.
- A call the API answers with an error is not charged.
- Each result has two parts: the API's JSON, unchanged, then the credits charged and remaining.

## Use it as a library

```go
ops, err := mcpserver.DefaultOperations()
// ...
s, err := mcpserver.New(ops, mcpserver.Options{Version: "1.0.0"})
// ...
http.Handle("/mcp", s.Handler())
```

`Options` has hooks for metrics and for changing the request sent to the API.

## Contributing

Issues and pull requests are welcome. Run `go vet ./... && go test ./...` before you send one.

`mcpserver/operations.json` is generated from the API's own definition, so changes made to it by hand are overwritten. If a tool's description or parameters are wrong, please open an issue.

## Licence

Copyright 2026 ArzDigital. [Apache License 2.0](LICENSE). The licence covers the code, not the ArzDigital name or logo.
