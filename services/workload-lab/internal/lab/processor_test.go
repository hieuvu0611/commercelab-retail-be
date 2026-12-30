package lab

import (
	"bytes"
	"image/png"
	"testing"
)

func TestCheckAllowed(t *testing.T) {
	cases := []struct {
		name    string
		appEnv  string
		token   string
		wantErr bool
	}{
		{name: "empty env", appEnv: "", token: "tok", wantErr: true},
		{name: "production env", appEnv: "production", token: "tok", wantErr: true},
		{name: "prod env", appEnv: "prod", token: "tok", wantErr: true},
		{name: "missing token", appEnv: "dev", token: "", wantErr: true},
		{name: "dev allowed", appEnv: "dev", token: "tok", wantErr: false},
		{name: "staging uppercase allowed", appEnv: "STAGING", token: "tok", wantErr: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"APP_ENV":                tc.appEnv,
				"INTERNAL_SERVICE_TOKEN": tc.token,
			}
			err := CheckAllowed(func(k string) string { return env[k] })
			if (err != nil) != tc.wantErr {
				t.Fatalf("CheckAllowed() err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestResizeSyntheticPNG(t *testing.T) {
	encoded, err := ResizeSyntheticPNG(512, 512, 128, 128)
	if err != nil {
		t.Fatalf("ResizeSyntheticPNG failed: %v", err)
	}
	if len(encoded) == 0 {
		t.Fatal("expected non-empty PNG output")
	}
	img, err := png.Decode(bytes.NewReader(encoded))
	if err != nil {
		t.Fatalf("png.Decode failed: %v", err)
	}
	bounds := img.Bounds()
	if bounds.Dx() != 128 || bounds.Dy() != 128 {
		t.Fatalf("decoded bounds = %dx%d, want 128x128", bounds.Dx(), bounds.Dy())
	}
}

func TestAggregateMatchesModes(t *testing.T) {
	streamSum, streamCount, err := Aggregate(10000, ModeStream)
	if err != nil {
		t.Fatalf("stream Aggregate failed: %v", err)
	}
	bufSum, bufCount, err := Aggregate(10000, ModeBuffered)
	if err != nil {
		t.Fatalf("buffered Aggregate failed: %v", err)
	}
	if streamCount != 10000 || bufCount != 10000 {
		t.Fatalf("counts = (%d, %d), want (10000, 10000)", streamCount, bufCount)
	}
	if streamSum != bufSum {
		t.Fatalf("sums differ: stream=%d buffered=%d", streamSum, bufSum)
	}
}

func TestRejectsInvalidParams(t *testing.T) {
	if _, err := ResizeSyntheticPNG(2049, 256, 64, 64); err == nil {
		t.Fatal("expected width > 2048 to be rejected")
	}
	if _, _, err := Aggregate(5_000_001, ModeStream); err == nil {
		t.Fatal("expected items > 5_000_000 to be rejected")
	}
	if _, _, err := Aggregate(10, "unknown"); err == nil {
		t.Fatal("expected unknown mode to be rejected")
	}
}
