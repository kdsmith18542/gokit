package form

import (
	"strings"
	"testing"

	"github.com/kdsmith18542/gokit/observability"
)

// Regression tests for the 2026-12-07 review fixes (B13, B14, B25).

type regressionAgeForm struct {
	Age int `form:"age" validate:"min=18"`
}

type regressionOneofForm struct {
	Color string `form:"color" validate:"oneof=red green"`
}

type regressionOneofCommaForm struct {
	AccountType string `form:"account_type" validate:"required,oneof=personal,business"`
}

type regressionUnknownRuleForm struct {
	Name string `form:"name" validate:"required,nosuchrule"`
}

type regressionNumericForm struct {
	Count   uint    `form:"count"`
	Ratio   float64 `form:"ratio"`
	Enabled bool    `form:"enabled"`
}

func TestRegression_OneofRejectsUnlistedValue(t *testing.T) {
	req := createRequest(map[string]string{"color": "purple"})

	var form regressionOneofForm
	errors := DecodeAndValidate(req, &form)

	if len(errors["color"]) == 0 {
		t.Errorf("Expected oneof to reject 'purple', got no errors (form: %+v)", form)
	}
}

func TestRegression_OneofAcceptsListedValue(t *testing.T) {
	req := createRequest(map[string]string{"color": "green"})

	var form regressionOneofForm
	errors := DecodeAndValidate(req, &form)

	if len(errors) > 0 {
		t.Errorf("Expected no errors for listed value, got: %v", errors)
	}
	if form.Color != "green" {
		t.Errorf("Expected Color 'green', got '%s'", form.Color)
	}
}

func TestRegression_OneofCommaSeparated(t *testing.T) {
	// The README documents the comma-separated form: oneof=personal,business
	req := createRequest(map[string]string{"account_type": "enterprise"})

	var form regressionOneofCommaForm
	errors := DecodeAndValidate(req, &form)

	if len(errors["account_type"]) == 0 {
		t.Errorf("Expected comma-separated oneof to reject 'enterprise', got no errors")
	}

	req = createRequest(map[string]string{"account_type": "business"})
	errors = DecodeAndValidate(req, &form)
	if len(errors) > 0 {
		t.Errorf("Expected no errors for 'business', got: %v", errors)
	}
}

func TestRegression_UnknownRuleFailsClosed(t *testing.T) {
	req := createRequest(map[string]string{"name": "alice"})

	var form regressionUnknownRuleForm
	errors := DecodeAndValidate(req, &form)

	found := false
	for _, msg := range errors["name"] {
		if strings.Contains(msg, "nosuchrule") {
			found = true
		}
	}
	if !found {
		t.Errorf("Expected unknown-rule error naming 'nosuchrule', got: %v", errors)
	}
}

func TestRegression_IntFieldIntegralFloat(t *testing.T) {
	req := createRequest(map[string]string{"age": "18.0"})

	var form regressionAgeForm
	errors := DecodeAndValidate(req, &form)

	if len(errors) > 0 {
		t.Errorf("Expected no errors for age=18.0, got: %v", errors)
	}
	if form.Age != 18 {
		t.Errorf("Expected Age 18, got %d", form.Age)
	}
}

func TestRegression_IntFieldNonIntegralFloatErrors(t *testing.T) {
	req := createRequest(map[string]string{"age": "18.5"})

	var form regressionAgeForm
	errors := DecodeAndValidate(req, &form)

	if len(errors["age"]) == 0 {
		t.Errorf("Expected conversion error for age=18.5, got no errors (Age=%d)", form.Age)
	}
}

func TestRegression_IntFieldUnparseableErrors(t *testing.T) {
	req := createRequest(map[string]string{"age": "abc"})

	var form regressionAgeForm
	errors := DecodeAndValidate(req, &form)

	if len(errors["age"]) == 0 {
		t.Errorf("Expected error for age=abc, got no errors (Age=%d)", form.Age)
	}
}

func TestRegression_NumericConversionErrors(t *testing.T) {
	req := createRequest(map[string]string{
		"count":   "-3",
		"ratio":   "not-a-number",
		"enabled": "maybe",
	})

	var form regressionNumericForm
	errors := DecodeAndValidate(req, &form)

	for _, field := range []string{"count", "ratio", "enabled"} {
		if len(errors[field]) == 0 {
			t.Errorf("Expected conversion error for field %q, got errors: %v", field, errors)
		}
	}
}

func TestRegression_NumericConversionSuccess(t *testing.T) {
	req := createRequest(map[string]string{
		"count":   "42.0",
		"ratio":   "1.5",
		"enabled": "true",
	})

	var form regressionNumericForm
	errors := DecodeAndValidate(req, &form)

	if len(errors) > 0 {
		t.Errorf("Expected no errors, got: %v", errors)
	}
	if form.Count != 42 || form.Ratio != 1.5 || !form.Enabled {
		t.Errorf("Unexpected decoded values: %+v", form)
	}
}

func TestRegression_EnableObservabilityDecodeDoesNotPanic(t *testing.T) {
	// form's init() calls observability.SetObserver(nil); decoding with
	// observability enabled must not dereference a nil observer.
	observability.SetObserver(nil)
	EnableObservability()
	t.Cleanup(func() { RegisterObserver(nil) })

	req := createRequest(map[string]string{"age": "20"})

	var form regressionAgeForm
	errors := DecodeAndValidate(req, &form)

	if len(errors) > 0 {
		t.Errorf("Expected no errors, got: %v", errors)
	}
	if form.Age != 20 {
		t.Errorf("Expected Age 20, got %d", form.Age)
	}
}
