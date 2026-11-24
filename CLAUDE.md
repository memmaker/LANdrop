<!-- claude-reflect: learned rules (saved from the band; edit freely) -->
## Learned rules
- Target only macOS and Windows for this project; do not add Linux support or Linux-specific code.
- Keep the MCP server (mcp.go) in step with every feature: expose new capabilities as tools or parameters, and update tool and parameter descriptions and the server instructions in the same change. The MCP server is the only agent-facing reference: no separate skill.
- Keep the MCP backend and its descriptions updated whenever related code changes.
- Do not add an 'all peers' targeting option; tools must require peers to be named explicitly.
<!-- end claude-reflect -->
