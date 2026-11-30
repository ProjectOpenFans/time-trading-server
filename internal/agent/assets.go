package agent

import "embed"

//go:generate go run ./cmd/agentgen

//go:embed runtime.json infra.md scenes/* skills/*
var assets embed.FS
