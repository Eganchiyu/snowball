package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"snowball/internal/memory"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}

	switch os.Args[1] {
	case "stats":
		runStats(os.Args[2:])
	case "search":
		runSearch(os.Args[2:])
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Println("Snowball CLI (M0)")
	fmt.Println("  snowball stats  [-seed ./seed]")
	fmt.Println("  snowball search [-seed ./seed] [-embed http://127.0.0.1:18781] [-chat <gid>] [-k 5] <query>")
}

func runStats(args []string) {
	fs := flag.NewFlagSet("stats", flag.ExitOnError)
	seedDir := fs.String("seed", "./seed", "path to snowball seed directory")
	_ = fs.Parse(args)

	seed, err := memory.OpenSeed(*seedDir)
	if err != nil {
		fatal(err)
	}
	t0 := time.Now()
	st, err := memory.OpenStore(seed.Dir, memory.NoopEmbedder{})
	if err != nil {
		fatal(err)
	}
	defer st.Close()
	loadDur := time.Since(t0)

	diaries, vecs, jargons, stickers, err := st.Stats()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("Seed: %s (loaded %d vectors into RAM in %v)\n", seed.Dir, vecs, loadDur.Round(time.Millisecond))
	fmt.Printf("  - diaries      : %d (with vectors: %d)\n", diaries, vecs)
	fmt.Printf("  - jargons      : %d\n", jargons)
	fmt.Printf("  - sticker_cache: %d\n", stickers)
	fmt.Printf("  - markdown     : %v\n", seed.ListNotes())
}

func runSearch(args []string) {
	fs := flag.NewFlagSet("search", flag.ExitOnError)
	seedDir := fs.String("seed", "./seed", "path to snowball seed directory")
	embedURL := fs.String("embed", "http://127.0.0.1:18781", "local ONNX embedder URL (empty for pure FTS5)")
	chatID := fs.String("chat", "", "optional current chat_id for relative boost")
	limit := fs.Int("k", 5, "number of diaries to return")
	_ = fs.Parse(args)

	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		fatal(fmt.Errorf("query text is required"))
	}

	var emb memory.Embedder = memory.NoopEmbedder{}
	if strings.TrimSpace(*embedURL) != "" {
		emb = memory.NewHTTPEmbedder(*embedURL, 2*time.Second)
	}

	st, err := memory.OpenStore(*seedDir, emb)
	if err != nil {
		fatal(err)
	}
	defer st.Close()

	t0 := time.Now()
	hits, err := st.SearchDiaries(context.Background(), query, memory.SearchOptions{
		ChatID: *chatID,
		Limit:  *limit,
	})
	dur := time.Since(t0)
	if err != nil {
		fatal(err)
	}

	fmt.Printf("Query: %q | hits=%d | elapsed=%v\n\n", query, len(hits), dur.Round(100*time.Microsecond))
	for i, h := range hits {
		preview := strings.ReplaceAll(h.Entry.Content, "\n", " ")
		if rs := []rune(preview); len(rs) > 120 {
			preview = string(rs[:120]) + "..."
		}
		fmt.Printf("#%d %s\n   %s\n\n", i+1, h.Debug, preview)
	}
}

func fatal(err error) {
	fmt.Fprintf(os.Stderr, "error: %v\n", err)
	os.Exit(1)
}
