package agent

import "embed"

//go:embed runtime.json infra.md scenes/* skills/*
var assets embed.FS
