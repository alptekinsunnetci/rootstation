package rtmp

import (
	"encoding/binary"
	"errors"
	"math"
)

// AMF0 (Action Message Format), as far as RTMP commands need it.

var errAMF = errors.New("invalid AMF0 data")

const maxDepth = 8

// Object is an AMF0 object or ECMA array.
type Object map[string]any

// decodeAMF reads all values of a command. Unknown types end with an error,
// because their length is unknown.
func decodeAMF(b []byte) (list []any, err error) {
	for len(b) > 0 {
		var v any
		if v, b, err = decodeValue(b, 0); err != nil {
			return list, err
		}
		list = append(list, v)
	}
	return list, nil
}

func decodeValue(b []byte, depth int) (any, []byte, error) {
	if len(b) == 0 || depth > maxDepth {
		return nil, nil, errAMF
	}
	t, b := b[0], b[1:]
	switch t {
	case 0: // number
		if len(b) < 8 {
			return nil, nil, errAMF
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), b[8:], nil
	case 1:
		if len(b) < 1 {
			return nil, nil, errAMF
		}
		return b[0] != 0, b[1:], nil
	case 2:
		return decodeString(b)
	case 3:
		return decodeObject(b, depth)
	case 5, 6: // null, undefined
		return nil, b, nil
	case 8: // the count in front is only a hint
		if len(b) < 4 {
			return nil, nil, errAMF
		}
		return decodeObject(b[4:], depth)
	case 10:
		if len(b) < 4 {
			return nil, nil, errAMF
		}
		n := binary.BigEndian.Uint32(b)
		b = b[4:]
		if uint64(n) > uint64(len(b)) { // every element has at least one byte
			return nil, nil, errAMF
		}
		list := []any{}
		for range n {
			var v any
			var err error
			if v, b, err = decodeValue(b, depth+1); err != nil {
				return nil, nil, err
			}
			list = append(list, v)
		}
		return list, b, nil
	case 11: // date: milliseconds and an unused time zone
		if len(b) < 10 {
			return nil, nil, errAMF
		}
		return math.Float64frombits(binary.BigEndian.Uint64(b)), b[10:], nil
	case 12: // long string
		if len(b) < 4 {
			return nil, nil, errAMF
		}
		n := binary.BigEndian.Uint32(b)
		if uint64(n) > uint64(len(b)-4) {
			return nil, nil, errAMF
		}
		return string(b[4 : 4+n]), b[4+n:], nil
	}
	return nil, nil, errAMF
}

func decodeString(b []byte) (string, []byte, error) {
	if len(b) < 2 {
		return "", nil, errAMF
	}
	n := int(binary.BigEndian.Uint16(b))
	if len(b) < 2+n {
		return "", nil, errAMF
	}
	return string(b[2 : 2+n]), b[2+n:], nil
}

func decodeObject(b []byte, depth int) (Object, []byte, error) {
	o := Object{}
	for {
		k, rest, err := decodeString(b)
		if err != nil {
			return nil, nil, err
		}
		if k == "" && len(rest) > 0 && rest[0] == 9 {
			return o, rest[1:], nil
		}
		var v any
		if v, b, err = decodeValue(rest, depth+1); err != nil {
			return nil, nil, err
		}
		o[k] = v
	}
}

// pair keeps the order of properties, which some encoders care about.
type pair struct {
	k string
	v any
}

func encodeAMF(values ...any) (b []byte) {
	str := func(s string) {
		b = binary.BigEndian.AppendUint16(b, uint16(len(s)))
		b = append(b, s...)
	}
	var enc func(v any)
	enc = func(v any) {
		switch v := v.(type) {
		case nil:
			b = append(b, 5)
		case bool:
			b = append(b, 1, 0)
			if v {
				b[len(b)-1] = 1
			}
		case int:
			b = append(b, 0)
			b = binary.BigEndian.AppendUint64(b, math.Float64bits(float64(v)))
		case float64:
			b = append(b, 0)
			b = binary.BigEndian.AppendUint64(b, math.Float64bits(v))
		case string:
			b = append(b, 2)
			str(v)
		case []pair:
			b = append(b, 3)
			for _, p := range v {
				str(p.k)
				enc(p.v)
			}
			b = append(b, 0, 0, 9)
		default:
			panic("rtmp: type cannot be encoded")
		}
	}
	for _, v := range values {
		enc(v)
	}
	return b
}
