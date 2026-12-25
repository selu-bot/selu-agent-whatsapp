// Package config holds every product choice of the skill in one place.
//
// Each value is the proposal of the investigation report (section 3 and 4)
// or, where the report left it open, the choice made while building.  All of
// them can be changed without touching code, through an environment variable
// of the container image (the Dockerfile is the place to set one).
package config

import (
	"os"
	"strconv"
	"time"
)

// Config is the set of product choices.
type Config struct {
	// How long a message stays in the skill's own store.
	Window time.Duration // WA_WINDOW_DAYS, default 14

	// Bursts in one chat become one item: an item is reported once the chat
	// has been quiet for CoalesceQuiet, and at the latest CoalesceMax after
	// the first message.  The quiet time is also the person's chance to read
	// or answer on their phone first, in which case nothing is reported.
	CoalesceQuiet time.Duration // WA_COALESCE_QUIET_S, default 30
	CoalesceMax   time.Duration // WA_COALESCE_MAX_S, default 120

	// A message older than this when it reaches the skill (replayed after a
	// long time offline) is kept for reading but not reported as news.
	ReportMaxAge time.Duration // WA_REPORT_MAX_AGE_H, default 24

	// How many messages the skill sends per rolling hour, direct and group
	// together.
	SendLimitPerHour int // WA_SEND_LIMIT_PER_HOUR, default 5

	// How long after sending "delete for everyone" is offered as undo.
	RevokeWindow time.Duration // WA_REVOKE_WINDOW_H, default 48

	// How long a pairing code is good for.  WhatsApp closes the login
	// connection after about 160 seconds.
	PairCodeTTL time.Duration // WA_PAIR_CODE_TTL_S, default 160

	// The name the link shows under "Linked devices" on the phone.  WhatsApp
	// only accepts "Browser (OS)" with a common browser and system.
	DeviceName string // WA_DEVICE_NAME, default "Chrome (Linux)"

	// Characters of a message an item carries.  The full text is fetched
	// with the detail tool.
	ExcerptLen int // WA_EXCERPT_LEN, default 160

	// Longest text a send tool accepts.
	MaxTextLen int // WA_MAX_TEXT_LEN, default 4096

	// Longest text sent with a picture or a file.  WhatsApp cuts a caption
	// at about this length.
	MaxCaptionLen int // WA_MAX_CAPTION_LEN, default 1024

	// The largest picture or file that is sent.  WhatsApp takes pictures up
	// to 16 MB; the container holds a file in memory while it is encrypted,
	// so the same limit goes for other files.
	MaxFileBytes int // WA_MAX_FILE_MB, default 16

	// How much memory a picture may take while it is turned into JPEG:
	// 48 MB is a picture of 12 megapixels.
	MaxDecodeBytes int // WA_MAX_PICTURE_DECODE_MB, default 48

	// Whether group messages that neither mention nor answer the person are
	// kept in the store, so a group can be read on request.  They are never
	// reported either way.
	StoreGroupMessages bool // WA_STORE_GROUP_MESSAGES, default true

	// How long a tool call waits for the connection before it answers from
	// what the store holds.
	ConnectWait time.Duration // WA_CONNECT_WAIT_S, default 20

	// How long the connect step waits for WhatsApp to hand out a pairing
	// code.  The server gives one call of the step 30 seconds and shows a
	// sentence of its own after that, so the skill answers before.
	PairWait time.Duration // WA_PAIR_WAIT_S, default 22
}

// Default returns the choices as built.
func Default() Config {
	return Config{
		Window:             14 * 24 * time.Hour,
		CoalesceQuiet:      30 * time.Second,
		CoalesceMax:        120 * time.Second,
		ReportMaxAge:       24 * time.Hour,
		SendLimitPerHour:   5,
		RevokeWindow:       48 * time.Hour,
		PairCodeTTL:        160 * time.Second,
		DeviceName:         "Chrome (Linux)",
		ExcerptLen:         160,
		MaxTextLen:         4096,
		MaxCaptionLen:      1024,
		MaxFileBytes:       16 << 20,
		MaxDecodeBytes:     48 << 20,
		StoreGroupMessages: true,
		ConnectWait:        20 * time.Second,
		PairWait:           22 * time.Second,
	}
}

// FromEnv returns the defaults with the environment's overrides applied.
func FromEnv() Config {
	c := Default()
	c.Window = days("WA_WINDOW_DAYS", c.Window)
	c.CoalesceQuiet = seconds("WA_COALESCE_QUIET_S", c.CoalesceQuiet)
	c.CoalesceMax = seconds("WA_COALESCE_MAX_S", c.CoalesceMax)
	c.ReportMaxAge = hours("WA_REPORT_MAX_AGE_H", c.ReportMaxAge)
	c.SendLimitPerHour = number("WA_SEND_LIMIT_PER_HOUR", c.SendLimitPerHour)
	c.RevokeWindow = hours("WA_REVOKE_WINDOW_H", c.RevokeWindow)
	c.PairCodeTTL = seconds("WA_PAIR_CODE_TTL_S", c.PairCodeTTL)
	if v := os.Getenv("WA_DEVICE_NAME"); v != "" {
		c.DeviceName = v
	}
	c.ExcerptLen = number("WA_EXCERPT_LEN", c.ExcerptLen)
	c.MaxTextLen = number("WA_MAX_TEXT_LEN", c.MaxTextLen)
	c.MaxCaptionLen = number("WA_MAX_CAPTION_LEN", c.MaxCaptionLen)
	c.MaxFileBytes = number("WA_MAX_FILE_MB", c.MaxFileBytes>>20) << 20
	c.MaxDecodeBytes = number("WA_MAX_PICTURE_DECODE_MB", c.MaxDecodeBytes>>20) << 20
	c.StoreGroupMessages = flag("WA_STORE_GROUP_MESSAGES", c.StoreGroupMessages)
	c.ConnectWait = seconds("WA_CONNECT_WAIT_S", c.ConnectWait)
	c.PairWait = seconds("WA_PAIR_WAIT_S", c.PairWait)
	return c
}

func number(name string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v >= 0 {
		return v
	}
	return fallback
}

func seconds(name string, fallback time.Duration) time.Duration {
	return time.Duration(number(name, int(fallback/time.Second))) * time.Second
}

func hours(name string, fallback time.Duration) time.Duration {
	return time.Duration(number(name, int(fallback/time.Hour))) * time.Hour
}

func days(name string, fallback time.Duration) time.Duration {
	return time.Duration(number(name, int(fallback/(24*time.Hour)))) * 24 * time.Hour
}

func flag(name string, fallback bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(name)); err == nil {
		return v
	}
	return fallback
}
