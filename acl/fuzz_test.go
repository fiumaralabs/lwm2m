package acl

import (
	"encoding/binary"
	"reflect"
	"testing"

	"github.com/fiumaralabs/lwm2m"
)

func FuzzFromNodes(f *testing.F) {
	// Object 3, instance 0, owner 101, default read and SSID 102 read/write.
	f.Add(uint16(4), uint16(3), uint16(0), uint16(101), uint16(102), []byte{2, 0, 0, 1, 2, 0, 102, 3})
	f.Add(uint16(0), uint16(6), uint16(65535), uint16(101), uint16(102), []byte{2, 0, 102, 16})
	f.Add(uint16(0), uint16(0), uint16(0), uint16(0), uint16(0), []byte{0, 0, 0, 0})
	f.Fuzz(func(t *testing.T, id, oid, iid, owner, ssid uint16, data []byte) {
		base := lwm2m.NewPath(2, id)
		nodes := []lwm2m.Node{
			lwm2m.ValueNode(base.Append(0), lwm2m.Integer(int64(oid))),
			lwm2m.ValueNode(base.Append(1), lwm2m.Integer(int64(iid))),
			lwm2m.ValueNode(base.Append(3), lwm2m.Integer(int64(owner))),
		}
		// Four-byte records vary the resource, ACL entry ID, and signed value.
		if len(data) > 1024 {
			data = data[:1024]
		}
		for len(data) >= 4 {
			resource := uint16(data[0] & 7)
			path := base.Append(resource)
			if data[0]&8 == 0 {
				path = path.Append(binary.BigEndian.Uint16(data[1:3]))
			}
			value := lwm2m.Integer(int64(int8(data[3])))
			if data[0]&16 != 0 {
				value = lwm2m.Unsigned(uint64(data[3]))
			}
			if data[0]&32 != 0 {
				path = lwm2m.NewPath(uint16(data[1]), id, resource)
			}
			nodes = append(nodes, lwm2m.ValueNode(path, value))
			data = data[4:]
		}
		first, err := FromNodes(nodes)
		second, err2 := FromNodes(nodes)
		if (err == nil) != (err2 == nil) || !reflect.DeepEqual(first, second) {
			t.Fatal("FromNodes is nondeterministic")
		}
		if err != nil {
			return
		}
		paths := []lwm2m.Path{lwm2m.NewPath(), lwm2m.NewPath(oid), lwm2m.NewPath(oid, iid), lwm2m.NewPath(oid, iid, 1)}
		for _, single := range []bool{false, true} {
			if Decide(first, ssid, oid, iid, single) != Decide(second, ssid, oid, iid, single) {
				t.Fatal("Decide is nondeterministic")
			}
			for op := Operation(0); op <= OpCreate+1; op++ {
				for _, path := range paths {
					if Allowed(first, ssid, op, path, single) != Allowed(second, ssid, op, path, single) {
						t.Fatal("Allowed is nondeterministic")
					}
				}
			}
			if !reflect.DeepEqual(Readable(first, ssid, paths, single), Readable(second, ssid, paths, single)) {
				t.Fatal("Readable is nondeterministic")
			}
		}
	})
}
