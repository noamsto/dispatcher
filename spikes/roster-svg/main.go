// Command roster-svg-spike renders crew roster snapshots as animated SVG.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	in := flag.String("in", "", "fixture JSON to render")
	dir := flag.String("dir", "tree", "direction: tree|lanes|repos")
	out := flag.String("out", "", "output SVG (default stdout)")
	all := flag.Bool("all", false, "render every direction for fixtures a,b,c into out/")
	fixtures := flag.Bool("fixtures", false, "write fixtures/{a,b,c}.json")
	flag.Parse()
	if err := run(*in, *dir, *out, *all, *fixtures); err != nil {
		fmt.Fprintln(os.Stderr, "roster-svg:", err)
		os.Exit(1)
	}
}

func run(in, dir, out string, all, fixtures bool) error {
	if fixtures {
		return writeFixtures("fixtures")
	}
	if all {
		return renderAll("fixtures", "out")
	}
	s, err := Load(in)
	if err != nil {
		return err
	}
	svg, err := render(dir, s)
	if err != nil {
		return err
	}
	if out == "" {
		_, err = fmt.Print(svg)
		return err
	}
	return os.WriteFile(out, []byte(svg), 0o644)
}

func renderAll(fixDir, outDir string) error {
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	for _, d := range directionNames {
		for _, f := range fixtureNames {
			s, err := Load(filepath.Join(fixDir, f+".json"))
			if err != nil {
				return err
			}
			svg, err := render(d, s)
			if err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(outDir, d+"-"+f+".svg"), []byte(svg), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}
