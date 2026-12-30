package services

import (
	"context"
	"fmt"
	"golang.org/x/sync/errgroup"
	"net/url"
	"sort"
	"sync/atomic"
)

// Movie discovery can return the worldwide premiere instead of a region's actual availability.
func (c *Catalog) regional(ctx context.Context, items []Object, region, mode, start, end string) ([]Object, error) {
	if len(items) == 0 {
		return items, nil
	}
	checked := make([]Object, len(items))
	var responses atomic.Int32
	var group errgroup.Group
	group.SetLimit(5)
	for index, item := range items {
		if ctx.Err() != nil {
			break
		}
		group.Go(func() error {
			var dates result
			if err := c.get(ctx, fmt.Sprintf("/movie/%d/release_dates", num(item["id"])), url.Values{}, &dates); err != nil {
				return nil
			}
			responses.Add(1)
			for _, row := range dates.Results {
				if row["iso_3166_1"] != region {
					continue
				}
				best := ""
				for _, entry := range arr(row["release_dates"]) {
					v := obj(entry)
					d := str(v["release_date"])
					k := num(v["type"])
					if len(d) < 10 || d[:10] < start || d[:10] > end {
						continue
					}
					if (mode == "theatre" && (k == 2 || k == 3) || mode != "theatre" && k == 4) && (best == "" || d[:10] < best) {
						best = d[:10]
					}
				}
				if best != "" {
					item["releaseDate"] = best
					checked[index] = item
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if responses.Load() == 0 {
		return nil, unavailable
	}
	out := []Object{}
	for _, item := range checked {
		if item != nil {
			out = append(out, item)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return str(out[i]["releaseDate"]) < str(out[j]["releaseDate"]) })
	return out, nil
}
