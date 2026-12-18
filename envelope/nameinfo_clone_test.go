package envelope

import (
	"reflect"
	"testing"
)

// Clone must not share memory with what it copied: a component hands out
// its names through Clone (agent/api, mailbox/api Names), and a caller
// editing them must not change what the socket answers. The test walks
// every field, so a slice, map or pointer added to NameInfo and not
// copied in Clone turns it red. It checks one level only: a field whose
// slice / map / pointer holds anything but scalars (a [][]int, a
// map[string][]int) stops the test, since Clone copying only the outer
// level would pass the pointer check — teach the test and Clone together.
func TestNameInfoClone_SharesNothing(t *testing.T) {
	var n NameInfo
	v := reflect.ValueOf(&n).Elem()
	typ := v.Type()
	for i := 0; i < v.NumField(); i++ {
		f, name := v.Field(i), typ.Field(i).Name
		switch k := f.Kind(); {
		case isScalar(k):
		case k == reflect.Slice:
			needScalar(t, name, f.Type().Elem())
			f.Set(reflect.MakeSlice(f.Type(), 1, 1))
		case k == reflect.Map:
			needScalar(t, name, f.Type().Key())
			needScalar(t, name, f.Type().Elem())
			f.Set(reflect.MakeMap(f.Type()))
			f.SetMapIndex(reflect.Zero(f.Type().Key()), reflect.Zero(f.Type().Elem()))
		case k == reflect.Pointer:
			needScalar(t, name, f.Type().Elem())
			f.Set(reflect.New(f.Type().Elem()))
		default:
			t.Fatalf("NameInfo.%s is a %s: this test does not know whether it can share memory; teach it (and Clone)", name, k)
		}
	}

	c := n.Clone()
	if !reflect.DeepEqual(c, n) {
		t.Fatalf("Clone() = %+v, want %+v", c, n)
	}
	cv := reflect.ValueOf(c)
	for i := 0; i < v.NumField(); i++ {
		f, g := v.Field(i), cv.Field(i)
		switch f.Kind() {
		case reflect.Slice, reflect.Map, reflect.Pointer:
			if f.UnsafePointer() == g.UnsafePointer() {
				t.Errorf("NameInfo.%s: Clone shares it with the original; copy it in Clone", typ.Field(i).Name)
			}
		}
	}
}

// needScalar stops the test when field holds an elem that is not a
// scalar: the one-level pointer check above cannot see whether Clone
// copied it.
func needScalar(t *testing.T, field string, elem reflect.Type) {
	t.Helper()
	if !isScalar(elem.Kind()) {
		t.Fatalf("NameInfo.%s holds a %s: this test checks one level only, so it cannot tell whether Clone copies it; teach it (and Clone)", field, elem)
	}
}

func isScalar(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.Complex64, reflect.Complex128:
		return true
	}
	return false
}
