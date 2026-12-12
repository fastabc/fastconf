package typeinfo

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FCTag holds all parsed directives from a struct field's `fc` tag.
type FCTag struct {
	Required bool
	Secret   bool
	Desc     string
	Min      *float64
	Max      *float64
	MinRaw   string
	MaxRaw   string
	OneOf    []string
}

// ParseFCTag strictly parses an `fc` struct tag, rejecting unknown directives,
// invalid numeric bounds, empty oneof lists, and inverted min > max ranges.
func ParseFCTag(tag string) (FCTag, error) {
	var out FCTag
	if strings.TrimSpace(tag) == "" {
		return out, nil
	}
	for raw := range strings.SplitSeq(tag, ",") {
		tok := strings.TrimSpace(raw)
		if tok == "" {
			continue
		}
		switch {
		case tok == "required":
			out.Required = true
		case tok == "secret":
			out.Secret = true
		case strings.HasPrefix(tok, "desc="):
			out.Desc = strings.TrimPrefix(tok, "desc=")
		case strings.HasPrefix(tok, "min="):
			rawNum := strings.TrimPrefix(tok, "min=")
			v, err := parseFiniteFloat(rawNum)
			if err != nil {
				return out, fmt.Errorf("invalid fc min %q: %w", tok, err)
			}
			out.Min = &v
			out.MinRaw = rawNum
		case strings.HasPrefix(tok, "max="):
			rawNum := strings.TrimPrefix(tok, "max=")
			v, err := parseFiniteFloat(rawNum)
			if err != nil {
				return out, fmt.Errorf("invalid fc max %q: %w", tok, err)
			}
			out.Max = &v
			out.MaxRaw = rawNum
		case strings.HasPrefix(tok, "oneof="):
			body := strings.TrimPrefix(tok, "oneof=")
			if body == "" {
				return out, fmt.Errorf("empty fc oneof directive")
			}
			out.OneOf = strings.Split(body, "|")
		default:
			return out, fmt.Errorf("unknown fc directive %q", tok)
		}
	}
	if out.Min != nil && out.Max != nil && out.invertedBounds() {
		return out, fmt.Errorf("fc min (%s) exceeds max (%s)", out.MinRaw, out.MaxRaw)
	}
	return out, nil
}

// Float conversion is monotonic, but adjacent large integers can round to
// the same float. Break ties with the same numeric grammar as compareNumeric.
func (tag FCTag) invertedBounds() bool {
	if *tag.Min != *tag.Max || tag.MinRaw == tag.MaxRaw {
		return *tag.Min > *tag.Max
	}
	lo, lok := new(big.Rat).SetString(tag.MinRaw)
	hi, hik := new(big.Rat).SetString(tag.MaxRaw)
	return lok && hik && lo.Cmp(hi) > 0
}

// ValidateFCTags checks every reachable struct field's `fc` tag for syntax
// errors, unknown directives, or invalid numeric bounds.
func ValidateFCTags(t reflect.Type) error {
	var firstErr error
	Reaches(t, func(typ reflect.Type) bool {
		if typ.Kind() != reflect.Struct {
			return false
		}
		for i := 0; i < typ.NumField(); i++ {
			f := typ.Field(i)
			if !f.IsExported() && !f.Anonymous {
				continue
			}
			tag := f.Tag.Get(TagKey)
			if tag == "" {
				continue
			}
			if _, err := ParseFCTag(tag); err != nil {
				name := FieldNamesOf(f).Primary
				if name == "" {
					name = f.Name
				}
				firstErr = fmt.Errorf("fc tag on %s: %w", name, err)
				return true
			}
		}
		return false
	})
	return firstErr
}

// fieldConstraint stores a field's path, index and parsed fc constraints.
type fieldConstraint struct {
	Path      string
	Index     []int
	Required  bool
	Min       *float64
	Max       *float64
	MinRaw    string
	MaxRaw    string
	OneOf     []string
	durations []time.Duration
}

var fieldMetaCache = NewCache[[]fieldConstraint]()

// parseFieldTag parses required, min, max and oneof constraints.
func parseFieldTag(tag string) fieldConstraint {
	parsed, err := ParseFCTag(tag)
	if err != nil {
		return fieldConstraint{}
	}
	return fieldConstraint{
		Required: parsed.Required,
		Min:      parsed.Min,
		Max:      parsed.Max,
		MinRaw:   parsed.MinRaw,
		MaxRaw:   parsed.MaxRaw,
		OneOf:    parsed.OneOf,
	}
}

// ParseDurationChoice normalizes a duration enum for comparison and schema output.
// Only enum tags support the original canonical integer nanosecond spelling.
func ParseDurationChoice(raw string) (time.Duration, string, error) {
	d, err := time.ParseDuration(raw)
	if err == nil {
		return d, raw, nil
	}
	n, parseErr := strconv.ParseInt(raw, 10, 64)
	if parseErr != nil || strconv.FormatInt(n, 10) != raw {
		return 0, "", err
	}
	d = time.Duration(n)
	return d, d.String(), nil
}

// fieldMetaPlanFor returns the cached metadata plan after pointer indirection; non-struct types yield nil.
func fieldMetaPlanFor(t reflect.Type) []fieldConstraint {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	return fieldMetaCache.GetOrCompute(t, func() []fieldConstraint {
		var entries []fieldConstraint
		Walk(t, func(path string, idx []int, f reflect.StructField) bool {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			tag := f.Tag.Get(TagKey)
			if tag != "" {
				spec := parseFieldTag(tag)
				if len(spec.OneOf) > 0 && ft == reflect.TypeFor[time.Duration]() {
					// Keep unmatched choices invalid, without making a malformed
					// alternative reject other choices or an optional nil field.
					spec.durations = make([]time.Duration, 0, len(spec.OneOf))
					for _, raw := range spec.OneOf {
						if d, _, err := ParseDurationChoice(raw); err == nil {
							spec.durations = append(spec.durations, d)
						}
					}
				}
				if spec.Required || spec.Min != nil || spec.Max != nil || len(spec.OneOf) > 0 {
					spec.Path = path
					spec.Index = append([]int(nil), idx...)
					entries = append(entries, spec)
				}
			}
			return ft.Kind() == reflect.Struct
		})
		return entries
	})
}

// Violation describes one field-metadata constraint failure.
type Violation struct {
	Path string
	Msg  string
}

// CheckFieldMeta walks target and reports violations of required / min / max / oneof constraints
// declared on the type. Returns nil when no metadata is registered.
func CheckFieldMeta(target any) []Violation {
	if target == nil {
		return nil
	}
	specs := fieldMetaPlanFor(reflect.TypeOf(target))
	if len(specs) == 0 {
		return nil
	}
	rv := reflect.ValueOf(target)
	var out []Violation
fields:
	for _, spec := range specs {
		fv := fieldAt(rv, spec.Index)
		if !fv.IsValid() {
			continue
		}
		if spec.Required && fv.IsZero() {
			out = append(out, Violation{Path: spec.Path, Msg: spec.Path + ": required field is empty"})
			continue
		}
		for fv.Kind() == reflect.Pointer {
			if fv.IsNil() {
				continue fields
			}
			fv = fv.Elem()
		}
		if (spec.Min != nil || spec.Max != nil) && isNumeric(fv) {
			valStr, _ := formatScalarValue(fv)
			if spec.Min != nil && compareNumeric(fv, spec.MinRaw, *spec.Min) < 0 {
				out = append(out, Violation{Path: spec.Path, Msg: fmt.Sprintf("%s: value %s below min %s", spec.Path, valStr, spec.MinRaw)})
			}
			if spec.Max != nil && compareNumeric(fv, spec.MaxRaw, *spec.Max) > 0 {
				out = append(out, Violation{Path: spec.Path, Msg: fmt.Sprintf("%s: value %s above max %s", spec.Path, valStr, spec.MaxRaw)})
			}
		}
		if spec.durations != nil {
			d := time.Duration(fv.Int())
			if !slices.Contains(spec.durations, d) {
				out = append(out, Violation{Path: spec.Path, Msg: fmt.Sprintf("%s: %q not in oneof %v", spec.Path, d.String(), spec.OneOf)})
			}
		} else if len(spec.OneOf) > 0 {
			got, ok := formatScalarValue(fv)
			if ok && !slices.Contains(spec.OneOf, got) {
				out = append(out, Violation{Path: spec.Path, Msg: fmt.Sprintf("%s: %q not in oneof %v", spec.Path, got, spec.OneOf)})
			}
		}
	}
	return out
}

func formatScalarValue(v reflect.Value) (string, bool) {
	switch v.Kind() {
	case reflect.String:
		return v.String(), true
	case reflect.Bool:
		return strconv.FormatBool(v.Bool()), true
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return strconv.FormatInt(v.Int(), 10), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return strconv.FormatUint(v.Uint(), 10), true
	case reflect.Float32:
		return strconv.FormatFloat(v.Float(), 'g', -1, 32), true
	case reflect.Float64:
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), true
	default:
		if v.CanInterface() {
			return fmt.Sprint(v.Interface()), true
		}
		return "", false
	}
}

func isNumeric(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// compareNumeric compares a numeric reflect.Value against a parsed bound
// without losing precision for 64-bit integers beyond 2^53.
func compareNumeric(v reflect.Value, boundRaw string, boundFloat float64) int {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		iv := v.Int()
		if b, err := strconv.ParseInt(boundRaw, 10, 64); err == nil {
			switch {
			case iv < b:
				return -1
			case iv > b:
				return 1
			default:
				return 0
			}
		}
		if br, ok := new(big.Rat).SetString(boundRaw); ok {
			return new(big.Rat).SetInt64(iv).Cmp(br)
		}
		return compareFloat(float64(iv), boundFloat)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		uv := v.Uint()
		if b, err := strconv.ParseUint(boundRaw, 10, 64); err == nil {
			switch {
			case uv < b:
				return -1
			case uv > b:
				return 1
			default:
				return 0
			}
		}
		if br, ok := new(big.Rat).SetString(boundRaw); ok {
			return new(big.Rat).SetInt(new(big.Int).SetUint64(uv)).Cmp(br)
		}
		return compareFloat(float64(uv), boundFloat)
	default:
		return compareFloat(v.Float(), boundFloat)
	}
}

func parseFiniteFloat(raw string) (float64, error) {
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, fmt.Errorf("must be a finite number")
	}
	return v, nil
}

func compareFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// fieldAt follows a metadata index without allocating optional parent objects. The final pointer
// is returned intact so required can inspect its nil value.
func fieldAt(value reflect.Value, index []int) reflect.Value {
	for _, i := range index {
		for value.Kind() == reflect.Pointer {
			if value.IsNil() {
				return reflect.Value{}
			}
			value = value.Elem()
		}
		if value.Kind() != reflect.Struct {
			return reflect.Value{}
		}
		value = value.Field(i)
	}
	return value
}
