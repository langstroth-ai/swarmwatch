package ingest

import (
	"encoding/base64"
	"errors"
	"fmt"

	"go.opentelemetry.io/collector/pdata/pcommon"
	"go.opentelemetry.io/collector/pdata/plog"
	"go.opentelemetry.io/collector/pdata/pmetric"
	"go.opentelemetry.io/collector/pdata/ptrace"
)

// Shape limits. Resource attributes are copied onto every record
// downstream, so they get the tightest byte budget, and the copies of all
// resources of a request share one budget (MaxResourceFanout): without
// these a request under the body limit could expand into gigabytes (a fat
// resource times many tiny spans). Metric points do not get resource
// copies.
const (
	DefaultMaxRecords    = 20000    // spans + span events, log records, or data points per request
	MaxAttributes        = 256      // attributes in any one map
	MaxResourceAttrBytes = 8 << 10  // resource attributes, keys and values
	MaxRecordAttrBytes   = 64 << 10 // any other attribute map
	MaxAttrDepth         = 32       // nested map/array attribute values
	// MaxResourceFanout bounds the resource attributes normalisation
	// copies onto records: per resource, its attribute cost (bytes plus
	// resourceEntryCost per attribute) times the records that get a copy,
	// summed over the request. It keeps the memory a request can make the
	// normaliser allocate for those copies within a small multiple of
	// this, whatever the body size (TestResourceFanoutBound).
	MaxResourceFanout = 32 << 20
	// resourceEntryCost is what one copied attribute costs beyond its
	// key and value bytes (a map entry and two string headers).
	resourceEntryCost = 64
)

// resourceCost is what copying m onto one record costs, for
// MaxResourceFanout. m has passed checkMap, so its byte size is bounded.
func resourceCost(m pcommon.Map) int {
	left := MaxResourceAttrBytes
	_ = mapSize(m, &left, 0)
	return MaxResourceAttrBytes - left + resourceEntryCost*m.Len()
}

// checkFanout charges copies of a resource onto records to *budget.
func checkFanout(budget *int, cost, records int) error {
	*budget -= cost * records
	if *budget < 0 {
		return fmt.Errorf("resource attributes copied onto %d records exceed %d bytes: send fewer records per request or fewer resource attributes", records, MaxResourceFanout)
	}
	return nil
}

// checkMap enforces the shape limits on one attribute map: at most
// MaxAttributes entries in it and in any nested map, values nested at most
// MaxAttrDepth maps/arrays deep, and at most maxBytes of keys and values
// (nested values included, measured roughly as their JSON size). The walk
// stops as soon as a limit is crossed, so its cost is bounded by the
// budget, not by the input.
func checkMap(m pcommon.Map, maxBytes int, what string) error {
	if m.Len() > MaxAttributes {
		return fmt.Errorf("%s: %d attributes, limit %d", what, m.Len(), MaxAttributes)
	}
	left := maxBytes
	if err := mapSize(m, &left, 0); err != nil {
		if errors.Is(err, errAttrBytes) {
			return fmt.Errorf("%s: attributes over %d bytes", what, maxBytes)
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	return nil
}

var (
	errAttrBytes = errors.New("attribute byte budget exceeded")
	errAttrDepth = fmt.Errorf("attribute values nested more than %d levels", MaxAttrDepth)
)

// mapSize charges m's keys and values to *left; depth is the number of
// maps/arrays m is nested in.
func mapSize(m pcommon.Map, left *int, depth int) error {
	if m.Len() > MaxAttributes {
		return fmt.Errorf("nested map: %d attributes, limit %d", m.Len(), MaxAttributes)
	}
	var err error
	m.Range(func(k string, v pcommon.Value) bool {
		*left -= len(k)
		err = valueSize(v, left, depth)
		return err == nil
	})
	return err
}

func valueSize(v pcommon.Value, left *int, depth int) error {
	switch v.Type() {
	case pcommon.ValueTypeStr:
		*left -= len(v.Str())
	case pcommon.ValueTypeBytes:
		*left -= base64.StdEncoding.EncodedLen(v.Bytes().Len())
	case pcommon.ValueTypeMap:
		if depth >= MaxAttrDepth {
			return errAttrDepth
		}
		*left -= 2
		if err := mapSize(v.Map(), left, depth+1); err != nil {
			return err
		}
	case pcommon.ValueTypeSlice:
		if depth >= MaxAttrDepth {
			return errAttrDepth
		}
		*left -= 2
		s := v.Slice()
		for i := 0; i < s.Len() && *left >= 0; i++ {
			*left-- // separator: an array of empty values is not free
			if err := valueSize(s.At(i), left, depth+1); err != nil {
				return err
			}
		}
	case pcommon.ValueTypeEmpty:
	default: // bool, int, double: a few bytes
		*left -= len(v.AsString())
	}
	if *left < 0 {
		return errAttrBytes
	}
	return nil
}

// maxJSONDepth bounds the nesting of an OTLP/JSON body before it is
// decoded. The decoder recurses once per level with no limit of its own
// (protobuf decoding stops at 100), so without this a 32 MiB body of
// nested kvlists means hundreds of thousands of stack frames. OTLP's own
// structure is about a dozen levels deep and each attribute nesting level
// adds four, so this admits everything MaxAttrDepth does.
const maxJSONDepth = 4*MaxAttrDepth + 64

// checkJSONDepth reports whether body nests objects/arrays deeper than
// maxJSONDepth, ignoring brackets inside strings.
func checkJSONDepth(body []byte) error {
	depth, inStr, esc := 0, false, false
	for _, c := range body {
		switch {
		case inStr:
			if esc {
				esc = false
			} else if c == '\\' {
				esc = true
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
		case c == '{' || c == '[':
			depth++
			if depth > maxJSONDepth {
				return fmt.Errorf("JSON nested more than %d levels", maxJSONDepth)
			}
		case c == '}' || c == ']':
			depth--
		}
	}
	return nil
}

func tooMany(n int) error {
	if n > DefaultMaxRecords {
		return fmt.Errorf("%d records in one request, limit %d", n, DefaultMaxRecords)
	}
	return nil
}

func checkTraces(td ptrace.Traces) error {
	count, fanout := 0, MaxResourceFanout
	rss := td.ResourceSpans()
	for i := 0; i < rss.Len(); i++ {
		rs := rss.At(i)
		if err := checkMap(rs.Resource().Attributes(), MaxResourceAttrBytes, "resource"); err != nil {
			return err
		}
		cost := resourceCost(rs.Resource().Attributes())
		sss := rs.ScopeSpans()
		for j := 0; j < sss.Len(); j++ {
			sps := sss.At(j).Spans()
			for k := 0; k < sps.Len(); k++ {
				sp := sps.At(k)
				count += 1 + sp.Events().Len()
				if err := tooMany(count); err != nil {
					return err
				}
				// The span, and for a span with events one more copy for
				// the span itself plus one per event (normalize.SpanEvents).
				copies := 1
				if n := sp.Events().Len(); n > 0 {
					copies += 1 + n
				}
				if err := checkFanout(&fanout, cost, copies); err != nil {
					return err
				}
				if err := checkMap(sp.Attributes(), MaxRecordAttrBytes, "span"); err != nil {
					return err
				}
				for e := 0; e < sp.Events().Len(); e++ {
					if err := checkMap(sp.Events().At(e).Attributes(), MaxRecordAttrBytes, "span event"); err != nil {
						return err
					}
				}
				for l := 0; l < sp.Links().Len(); l++ {
					if err := checkMap(sp.Links().At(l).Attributes(), MaxRecordAttrBytes, "span link"); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

func checkLogs(ld plog.Logs) error {
	count, fanout := 0, MaxResourceFanout
	rls := ld.ResourceLogs()
	for i := 0; i < rls.Len(); i++ {
		rl := rls.At(i)
		if err := checkMap(rl.Resource().Attributes(), MaxResourceAttrBytes, "resource"); err != nil {
			return err
		}
		cost := resourceCost(rl.Resource().Attributes())
		sls := rl.ScopeLogs()
		for j := 0; j < sls.Len(); j++ {
			lrs := sls.At(j).LogRecords()
			count += lrs.Len()
			if err := tooMany(count); err != nil {
				return err
			}
			if err := checkFanout(&fanout, cost, lrs.Len()); err != nil {
				return err
			}
			for k := 0; k < lrs.Len(); k++ {
				if err := checkMap(lrs.At(k).Attributes(), MaxRecordAttrBytes, "log record"); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkMetrics(md pmetric.Metrics) error {
	if err := tooMany(md.DataPointCount()); err != nil {
		return err
	}
	rms := md.ResourceMetrics()
	for i := 0; i < rms.Len(); i++ {
		rm := rms.At(i)
		if err := checkMap(rm.Resource().Attributes(), MaxResourceAttrBytes, "resource"); err != nil {
			return err
		}
		sms := rm.ScopeMetrics()
		for j := 0; j < sms.Len(); j++ {
			ms := sms.At(j).Metrics()
			for k := 0; k < ms.Len(); k++ {
				if err := checkPoints(ms.At(k)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func checkPoints(m pmetric.Metric) error {
	var attrs []pcommon.Map
	switch m.Type() {
	case pmetric.MetricTypeGauge:
		for i := 0; i < m.Gauge().DataPoints().Len(); i++ {
			attrs = append(attrs, m.Gauge().DataPoints().At(i).Attributes())
		}
	case pmetric.MetricTypeSum:
		for i := 0; i < m.Sum().DataPoints().Len(); i++ {
			attrs = append(attrs, m.Sum().DataPoints().At(i).Attributes())
		}
	case pmetric.MetricTypeHistogram:
		for i := 0; i < m.Histogram().DataPoints().Len(); i++ {
			attrs = append(attrs, m.Histogram().DataPoints().At(i).Attributes())
		}
	case pmetric.MetricTypeExponentialHistogram:
		for i := 0; i < m.ExponentialHistogram().DataPoints().Len(); i++ {
			attrs = append(attrs, m.ExponentialHistogram().DataPoints().At(i).Attributes())
		}
	case pmetric.MetricTypeSummary:
		for i := 0; i < m.Summary().DataPoints().Len(); i++ {
			attrs = append(attrs, m.Summary().DataPoints().At(i).Attributes())
		}
	}
	for _, a := range attrs {
		if err := checkMap(a, MaxRecordAttrBytes, "data point"); err != nil {
			return err
		}
	}
	return nil
}
