package metrics

import (
	"reflect"
	"testing"

	"github.com/fdefilippo/resman/config"
)

// NewPrometheusExporter returns a nil exporter when ENABLE_PROMETHEUS is false, and
// callers hold it in interfaces that are not nil. Every method must accept it.
func TestDisabledExporterAcceptsEveryCall(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.EnablePrometheus = false
	exporter, err := NewPrometheusExporter(cfg)
	if err != nil || exporter != nil {
		t.Fatalf("disabled exporter = %v, %v; want nil, nil", exporter, err)
	}
	value := reflect.ValueOf(exporter)
	for i := range value.NumMethod() {
		t.Run(value.Type().Method(i).Name, func(t *testing.T) {
			defer func() {
				if failure := recover(); failure != nil {
					t.Errorf("a disabled exporter panics: %v", failure)
				}
			}()
			method := value.Method(i)
			arguments := make([]reflect.Value, method.Type().NumIn())
			for j := range arguments {
				parameter := method.Type().In(j)
				arguments[j] = reflect.Zero(parameter)
				if parameter.Kind() == reflect.Int64 || parameter.Kind() == reflect.Int {
					// A range check must not hide a missing guard.
					arguments[j] = reflect.ValueOf(1).Convert(parameter)
				}
			}
			method.Call(arguments)
		})
	}
}
