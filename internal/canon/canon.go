// Package canon encodes arbitrary Go values into canonical bytes: equal
// values always encode the same, on every machine and in every process.
//
// The simulator uses it to fold message contents into the trace hash and to
// notice messages that change after they were sent. fmt's %v cannot do that
// job because it prints pointer addresses, and encoding/gob and encoding/json
// ignore unexported fields. canon follows pointers, sorts map keys, reads
// unexported fields, and refuses values that have no stable meaning
// (functions, channels, unsafe pointers) instead of guessing.
//
// The encoding is for hashing and comparing only. There is no decoder.
package canon

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"time"
)

// MaxDepth bounds nesting, so a cyclic value yields an error rather than a
// stack overflow.
const MaxDepth = 100

// ErrUnsupported reports a value with no canonical form.
var ErrUnsupported = errors.New("canon: value has no canonical encoding")

// ErrTooDeep reports a value nested beyond MaxDepth, usually a cycle.
var ErrTooDeep = errors.New("canon: value is cyclic or nested too deeply")

var timeType = reflect.TypeFor[time.Time]()

// Append appends the canonical encoding of v, including its dynamic type, to
// dst and returns the extended slice. On error it returns dst unchanged.
func Append(dst []byte, v any) ([]byte, error) {
	out, err := appendDynamic(dst, reflect.ValueOf(v), 0)
	if err != nil {
		return dst, err
	}
	return out, nil
}

// Hash64 returns a 64-bit FNV-1a hash of b.
func Hash64(b []byte) uint64 {
	h := uint64(14695981039346656037)
	for _, c := range b {
		h ^= uint64(c)
		h *= 1099511628211
	}
	return h
}

// appendDynamic encodes a value held in an interface: its type, then itself.
func appendDynamic(b []byte, v reflect.Value, depth int) ([]byte, error) {
	if !v.IsValid() {
		return append(b, 0), nil
	}
	b = append(b, 1)
	t := v.Type()
	// Qualify named types by import path: two packages called "api" may both
	// define a Request.
	if t.PkgPath() != "" {
		b = appendString(b, t.PkgPath())
		b = appendString(b, t.Name())
	} else {
		b = appendString(b, "")
		b = appendString(b, t.String())
	}
	return appendValue(b, v, depth+1)
}

func appendValue(b []byte, v reflect.Value, depth int) ([]byte, error) {
	if depth > MaxDepth {
		return nil, ErrTooDeep
	}
	switch v.Kind() {
	case reflect.Bool:
		if v.Bool() {
			return append(b, 1), nil
		}
		return append(b, 0), nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return binary.AppendVarint(b, v.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return binary.AppendUvarint(b, v.Uint()), nil
	case reflect.Float32, reflect.Float64:
		return appendFloat(b, v.Float()), nil
	case reflect.Complex64, reflect.Complex128:
		c := v.Complex()
		return appendFloat(appendFloat(b, real(c)), imag(c)), nil
	case reflect.String:
		return appendString(b, v.String()), nil
	case reflect.Slice:
		// nil and empty slices behave differently in some protocols (and in
		// encoding/json), so they stay distinguishable.
		if v.IsNil() {
			return append(b, 0), nil
		}
		return appendList(append(b, 1), v, depth)
	case reflect.Array:
		return appendList(b, v, depth)
	case reflect.Pointer:
		if v.IsNil() {
			return append(b, 0), nil
		}
		return appendValue(append(b, 1), v.Elem(), depth+1)
	case reflect.Interface:
		return appendDynamic(b, v.Elem(), depth)
	case reflect.Struct:
		return appendStruct(b, v, depth)
	case reflect.Map:
		return appendMap(b, v, depth)
	default: // Func, Chan, UnsafePointer
		return nil, fmt.Errorf("%w: %s", ErrUnsupported, v.Type())
	}
}

func appendList(b []byte, v reflect.Value, depth int) ([]byte, error) {
	n := v.Len()
	b = binary.AppendUvarint(b, uint64(n))
	if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
		return append(b, v.Bytes()...), nil
	}
	var err error
	for i := range n {
		if b, err = appendValue(b, v.Index(i), depth+1); err != nil {
			return nil, err
		}
	}
	return b, nil
}

func appendStruct(b []byte, v reflect.Value, depth int) ([]byte, error) {
	if v.Type() == timeType {
		// time.Time holds a *Location and an optional monotonic reading;
		// neither is part of the instant. Unexported fields cannot be
		// converted back to a time.Time through reflection.
		if !v.CanInterface() {
			return nil, fmt.Errorf("%w: time.Time in an unexported field", ErrUnsupported)
		}
		t := v.Interface().(time.Time)
		b = binary.AppendVarint(b, t.Unix())
		return binary.AppendVarint(b, int64(t.Nanosecond())), nil
	}
	var err error
	for i := range v.NumField() {
		if b, err = appendValue(b, v.Field(i), depth+1); err != nil {
			return nil, fmt.Errorf("%s.%s: %w", v.Type(), v.Type().Field(i).Name, err)
		}
	}
	return b, nil
}

func appendMap(b []byte, v reflect.Value, depth int) ([]byte, error) {
	if v.IsNil() {
		return append(b, 0), nil
	}
	type entry struct{ key, val []byte }
	entries := make([]entry, 0, v.Len())
	it := v.MapRange() //dst:allow entries are sorted by encoded key below
	for it.Next() {
		k, err := appendValue(nil, it.Key(), depth+1)
		if err != nil {
			return nil, err
		}
		val, err := appendValue(nil, it.Value(), depth+1)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry{k, val})
	}
	slices.SortFunc(entries, func(x, y entry) int {
		if c := bytes.Compare(x.key, y.key); c != 0 {
			return c
		}
		// Only NaN keys can collide; their values settle the order.
		return bytes.Compare(x.val, y.val)
	})
	b = append(b, 1)
	b = binary.AppendUvarint(b, uint64(len(entries)))
	for _, e := range entries {
		b = append(b, e.key...)
		b = append(b, e.val...)
	}
	return b, nil
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

func appendFloat(b []byte, f float64) []byte {
	bits := math.Float64bits(f)
	if f != f {
		bits = math.Float64bits(math.NaN()) // NaN payloads vary by platform
	}
	return binary.LittleEndian.AppendUint64(b, bits)
}
