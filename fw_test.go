package main

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
)

// blCRC 和 px_uploader.py 的 firmware.crc() 算出来要一样
func TestBlCRCMatchesPython(t *testing.T) {
	py := `
import sys,array
sys.path.insert(0, sys.argv[1])
import importlib.util
spec=importlib.util.spec_from_file_location("u", sys.argv[1]+"/px_uploader.py"); u=importlib.util.module_from_spec(spec); spec.loader.exec_module(u)
f=u.firmware.__new__(u.firmware); f.image=bytearray(range(256))*37+bytearray(b'\x01\x02\x03\x04'); print(f.crc(16384))`
	tools := os.Getenv("HOME") + "/nxqgc/PX4-Autopilot-1.17.0/Tools"
	if _, err := os.Stat(tools + "/px_uploader.py"); err != nil {
		t.Skip("没有 px_uploader.py")
	}
	out, err := exec.Command("python3", "-c", py, tools).CombinedOutput()
	if err != nil {
		t.Skipf("python 跑不了: %v %s", err, out)
	}
	want, _ := strconv.ParseUint(strings.TrimSpace(string(out)), 10, 32)
	img := make([]byte, 0, 256*37+4)
	for i := 0; i < 37; i++ {
		for k := 0; k < 256; k++ {
			img = append(img, byte(k))
		}
	}
	img = append(img, 1, 2, 3, 4)
	if got := blCRC(img, 16384); uint64(got) != want {
		t.Fatalf("CRC %08x，python %08x", got, want)
	}
}

func TestParseRealPx4(t *testing.T) {
	b, err := os.ReadFile(os.Getenv("HOME") + "/nxqgc/PX4-1.17.0-micoair743v2-indoor-o4-armmode-ifilt.px4")
	if err != nil {
		t.Skip("没有固件文件")
	}
	f, err := parsePx4("x", b)
	if err != nil {
		t.Fatal(err)
	}
	if f.BoardID != 1179 || len(f.bin) < f.ImageSize || len(f.bin)%4 != 0 {
		t.Fatalf("解析不对 %+v len=%d", f.Info(), len(f.bin))
	}
}
