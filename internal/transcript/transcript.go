// Package transcript knows the hosts' own conversation records. It reads Claude Code's conversation
// records (JSONL): Reader takes from them what the person said, for the user's-words check of a quote
// (a host.UtteranceSource), and for a learning run gives the digest of a window of a session
// (memory.LearnWindow) and says whether the person said a quote in it. The record's format is known
// here only; the memory package gets cursors and words, never the format.
package transcript
