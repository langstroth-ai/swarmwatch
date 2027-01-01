package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"sort"
	"strings"

	"github.com/langstroth-ai/swarmwatch/internal/scrape"
)

type scrapeOpts struct{ profile string }

func (o *scrapeOpts) flags() *flag.FlagSet {
	fs := newFlagSet("scrape")
	fs.StringVar(&o.profile, "profile", scrape.ProfileGeneric, "scrape profile ("+strings.Join(scrape.Profiles, ", ")+")")
	return fs
}

func runScrape(ctx context.Context, args []string, stdout io.Writer) error {
	var o scrapeOpts
	fs := o.flags()
	if err := parseFlags(fs, args, stdout); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return usagef("scrape", "want one URL")
	}
	profile := &o.profile
	if !slices.Contains(scrape.Profiles, *profile) {
		return usagef("scrape", "unknown profile %q (known: %s)", *profile, strings.Join(scrape.Profiles, ", "))
	}
	s := &scrape.Scraper{}
	pts, err := s.Once(ctx, scrape.Target{Name: "cli", URL: fs.Arg(0), Profile: *profile})
	if err != nil {
		return err
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Name < pts[j].Name })
	for _, p := range pts {
		fmt.Fprintf(stdout, "%-60s %v %g\n", p.Name, p.Labels, p.Value)
	}
	return nil
}
