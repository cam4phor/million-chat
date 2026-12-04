package main

import (
	"time"

	"github.com/million-chat/mc/internal/meta"
)

var testNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func metaMessage() meta.Message { return meta.Message{Text: "hi"} }
