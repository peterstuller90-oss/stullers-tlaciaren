package main

import (
	"bytes"
	"os"
	"testing"
)

func TestReference(t *testing.T) {
	px, err := os.ReadFile("testdata/px.rgb")
	if err != nil {
		t.Skip()
	}
	rgba := make([]byte, len(px)/3*4)
	gray := make([]byte, len(rgba))
	for i := 0; i < len(px)/3; i++ {
		copy(rgba[i*4:], px[i*3:i*3+3])
		gray[i*4], gray[i*4+1], gray[i*4+2] = px[i*3], px[i*3], px[i*3]
	}
	for _, c := range []struct {
		f    string
		m, q byte
		mono bool
		n    int
	}{
		{"ref_COLOR_PLAIN_NORMAL_1.prn", 0, 1, false, 1}, {"ref_COLOR_PLAIN_HIGH_1.prn", 0, 2, false, 1},
		{"ref_MONO_PLAIN_NORMAL_1.prn", 0, 1, true, 1}, {"ref_COLOR_PLAIN_NORMAL_2.prn", 0, 1, false, 2}, {"ref_COLOR_PMPHOTO_NORMAL_1.prn", 11, 1, false, 1}} {
		ref, _ := os.ReadFile("testdata/" + c.f)
		src := rgba
		if c.mono {
			src = gray
		}
		pg := escprPage(src, 2892, 4125, c.mono)
		got := buildJob(papers["A4"], c.m, c.q, c.mono, false, [][]byte{pg}, c.n)
		g := bytes.Join(got, nil)
		if !bytes.Equal(g, ref) {
			i := 0
			for i < len(g) && i < len(ref) && g[i] == ref[i] {
				i++
			}
			t.Errorf("%s differs at %d (len %d/%d)", c.f, i, len(g), len(ref))
		}
	}
}
