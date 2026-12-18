package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPublicGuides(t *testing.T) {
	link := regexp.MustCompile(`\]\(([^) ]+)\)`)
	read := regexp.MustCompile(`GET /api/companion/v1/([^?\s` + "\x60" + `]+)`)
	for _, suffix := range []string{"", ".zh-Hans", ".zh-Hant"} {
		for _, path := range []string{"README" + suffix + ".md", "docs/guide" + suffix + ".md"} {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			body := string(data)
			if strings.HasPrefix(path, "README") && !strings.Contains(body, "(docs/guide"+suffix+".md)") {
				t.Errorf("%s missing guide", path)
			}
			for _, m := range link.FindAllStringSubmatch(body, -1) {
				target, _, _ := strings.Cut(m[1], "#")
				if target == "" || strings.Contains(target, ":") {
					continue
				}
				if _, err := os.Stat(filepath.Join(filepath.Dir(path), target)); err != nil {
					t.Errorf("%s broken link %q", path, target)
				}
			}
			seen := map[string]bool{}
			for _, m := range read.FindAllStringSubmatch(body, -1) {
				route := strings.NewReplacer("{car_id}", "1", "{id}", "1").Replace(m[1])
				if !ownerResourcePath.MatchString(route) {
					t.Errorf("%s unrecognized route %q", path, route)
				}
				seen[route] = true
			}
			required := []string{"capabilities", "cars/1/parking-temperature-history"}
			if strings.HasPrefix(path, "README") {
				required = append(required, "home-locations", "cars/1/tire-pressure-history", "cars/1/road-coverage", "cars/1/road-parking")
			}
			for _, route := range required {
				if !seen[route] {
					t.Errorf("%s missing %q", path, route)
				}
			}
		}
	}
}
