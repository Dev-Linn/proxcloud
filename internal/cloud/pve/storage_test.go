package pve

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// LVM and LVM-thin stores send ctime as a string, file stores as a number, ZFS not at all.
func TestStorageContentsCTime(t *testing.T) {
	for _, tt := range []struct {
		name, ctime string
		want        int64
		wantErr     bool
	}{
		{name: "string", ctime: `,"ctime":"4102444800"`, want: 4102444800}, // beyond 32 bits
		{name: "number", ctime: `,"ctime":1767225600`, want: 1767225600},
		{name: "absent"},
		{name: "null", ctime: `,"ctime":null`},
		{name: "empty string", ctime: `,"ctime":""`},
		{name: "not a number", ctime: `,"ctime":"yesterday"`, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, c := fakePVE(t, map[string]func(http.ResponseWriter, *http.Request){
				"GET /api2/json/nodes/pve1/storage/local-lvm/content": func(w http.ResponseWriter, _ *http.Request) {
					fmt.Fprintf(w, `{"data":[{"content":"images"%s,"format":"raw","size":8589934592,"vmid":101,"volid":"local-lvm:vm-101-disk-0","vtype":"vm-vol"},
						{"content":"images","format":"raw","size":4194304,"vmid":102,"volid":"local-lvm:vm-102-cloudinit","vtype":"vm-vol"}]}`, tt.ctime)
				},
			})
			rows, err := c.StorageContents(context.Background(), "pve1", "local-lvm", "images", 0)
			if tt.wantErr {
				if err == nil || !strings.Contains(err.Error(), "ctime") {
					t.Fatalf("rows = %+v, err = %v; want an error that names ctime", rows, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 2 || int64(rows[0].CTime) != tt.want || rows[0].Size != 8589934592 || rows[0].VMID != 101 || rows[1].VolID != "local-lvm:vm-102-cloudinit" {
				t.Fatalf("rows = %+v; want both, the first with ctime %d", rows, tt.want)
			}
		})
	}
}
