package metrics

import (
	"context"
	"time"

	dto "github.com/prometheus/client_model/go"
)

// Sample is one value of a catalog family computed outside this package
// (the colony views, internal/colony). Labels are in catalog order.
type Sample struct {
	Name   string   `json:"name"`
	Value  float64  `json:"value"`
	Labels []string `json:"labels,omitempty"`
}

// ExtraSource returns extra samples at now.
type ExtraSource func(ctx context.Context, now time.Time) ([]Sample, error)

// extra adds samples; a gauge sample replaces, a counter sample adds.
// Samples of unknown families or with the wrong label count are skipped,
// so a bad extra source can't take /metrics down.
func (b *builder) extra(ss []Sample) {
	for _, x := range ss {
		f := b.fams[x.Name]
		if f == nil || len(x.Labels) != len(f.desc.Labels) {
			continue
		}
		if f.desc.Type == dto.MetricType_COUNTER {
			b.add(x.Name, x.Value, x.Labels...)
		} else {
			b.set(x.Name, x.Value, x.Labels...)
		}
	}
}

func init() { Catalog = append(Catalog, ColonyCatalog...) }
