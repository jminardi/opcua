package server

import (
	"math"
	"reflect"

	"github.com/gopcua/opcua/ua"
)

// dataChangeFilter is the DataChangeFilter a client asked for on a monitored
// item. It decides which writes to the node are reported to the client.
//
// https://reference.opcfoundation.org/Core/Part4/v105/docs/7.22.2
type dataChangeFilter struct {
	trigger  ua.DataChangeTrigger
	deadband float64 // absolute; zero means none
}

// defaultDataChangeFilter is what applies when a client sends no filter: a
// notification when the status or the value changes.
var defaultDataChangeFilter = dataChangeFilter{trigger: ua.DataChangeTriggerStatusValue}

// parseMonitoringFilter reads the filter of a monitored item request. It
// returns a status other than Good for a filter the server cannot apply, so
// the item is refused and not created with a filter that is ignored. The
// statuses are the operation level results of CreateMonitoredItems.
//
// https://reference.opcfoundation.org/Core/Part4/v105/docs/5.13.2.4
func parseMonitoringFilter(params *ua.MonitoringParameters, attribute ua.AttributeID) (dataChangeFilter, ua.StatusCode) {
	if params == nil || params.Filter == nil || params.Filter.Value == nil {
		return defaultDataChangeFilter, ua.StatusOK
	}
	var f *ua.DataChangeFilter
	switch v := params.Filter.Value.(type) {
	case *ua.DataChangeFilter:
		f = v
	case ua.DataChangeFilter:
		f = &v
	default:
		// The server has no events and no aggregates.
		return dataChangeFilter{}, ua.StatusBadMonitoredItemFilterUnsupported
	}
	if attribute != ua.AttributeIDValue {
		// A DataChangeFilter is for the Value of a Variable (5.13.1.4).
		return dataChangeFilter{}, ua.StatusBadFilterNotAllowed
	}
	if f.Trigger > ua.DataChangeTriggerStatusValueTimestamp {
		return dataChangeFilter{}, ua.StatusBadMonitoredItemFilterInvalid
	}

	out := dataChangeFilter{trigger: f.Trigger}
	switch ua.DeadbandType(f.DeadbandType) {
	case ua.DeadbandTypeNone:
	case ua.DeadbandTypeAbsolute:
		if f.DeadbandValue < 0 || math.IsNaN(f.DeadbandValue) {
			return dataChangeFilter{}, ua.StatusBadMonitoredItemFilterInvalid
		}
		out.deadband = f.DeadbandValue
	case ua.DeadbandTypePercent:
		// A percent deadband is a share of the node's EURange (OPC 10000-8),
		// which this server does not publish.
		return dataChangeFilter{}, ua.StatusBadMonitoredItemFilterUnsupported
	default:
		return dataChangeFilter{}, ua.StatusBadMonitoredItemFilterInvalid
	}
	return out, ua.StatusOK
}

// changed reports whether next differs from last, the value last queued for
// the client, as the filter defines a change. A change of status is always
// reported, and the deadband does not apply to it.
func (f dataChangeFilter) changed(last, next *ua.DataValue) bool {
	if last == nil || next == nil {
		return last != next
	}
	if last.Status != next.Status {
		return true
	}
	if f.trigger == ua.DataChangeTriggerStatus {
		return false
	}
	if valueChanged(last.Value, next.Value, f.deadband) {
		return true
	}
	if f.trigger == ua.DataChangeTriggerStatusValueTimestamp {
		return !last.SourceTimestamp.Equal(next.SourceTimestamp)
	}
	return false
}

// valueChanged compares two values. A deadband applies to numbers and to
// one-dimensional arrays of numbers, and reports a change when a difference
// exceeds it. An array also changes when its length does. Any other value
// changes when it is not equal.
func valueChanged(a, b *ua.Variant, deadband float64) bool {
	if a == nil || b == nil {
		return a != b
	}
	av, bv := a.Value(), b.Value()
	if deadband > 0 {
		if x, ok := toFloat64(av); ok {
			if y, ok := toFloat64(bv); ok {
				return math.Abs(x-y) > deadband
			}
		}
		if changed, ok := arrayChanged(av, bv, deadband); ok {
			return changed
		}
	}
	return !reflect.DeepEqual(av, bv)
}

// arrayChanged compares two arrays of numbers element by element. ok is
// false when a or b is not such an array, and the caller compares them for
// equality instead.
func arrayChanged(a, b interface{}, deadband float64) (changed, ok bool) {
	if _, isByteString := a.([]byte); isByteString {
		return false, false
	}
	ra, rb := reflect.ValueOf(a), reflect.ValueOf(b)
	if ra.Kind() != reflect.Slice || rb.Kind() != reflect.Slice {
		return false, false
	}
	if ra.Len() != rb.Len() {
		return true, true
	}
	for i := 0; i < ra.Len(); i++ {
		x, xok := toFloat64(ra.Index(i).Interface())
		y, yok := toFloat64(rb.Index(i).Interface())
		if !xok || !yok {
			return false, false
		}
		if math.Abs(x-y) > deadband {
			changed = true
		}
	}
	return changed, true
}

func toFloat64(v interface{}) (float64, bool) {
	switch n := v.(type) {
	case int8:
		return float64(n), true
	case int16:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint8:
		return float64(n), true
	case uint16:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	}
	return 0, false
}
