package util

import (
	"context"
	"testing"
)

func Test_IsoFromCloudInit(t *testing.T) {
	type args struct {
		ci CloudInit
	}
	tests := []struct {
		name    string
		args    args
		wantErr bool
	}{
		{
			name: "Test case 1",
			args: args{
				ci: CloudInit{
					MetaData:      "meta-data",
					UserData:      "user-data",
					NetworkConfig: "network-config",
				},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := IsoFromCloudInit(context.Background(), tt.args.ci)
			if (err != nil) != tt.wantErr {
				t.Errorf("isoFromCloudInit() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
		})
	}
}

func Test_removeTmpIsoDirectory(t *testing.T) {
	type args struct {
		iso string
	}
	tests := []struct {
		name string
		args args
	}{
		// TODO: Add test cases.
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			removeTmpIsoDirectory(context.Background(), tt.args.iso)
		})
	}
}

func TestWithFormat(t *testing.T) {
	cases := map[string]string{
		"packages: [htop]":                       "#cloud-config\npackages: [htop]",
		"#cloud-config\npackages: [htop]":        "#cloud-config\npackages: [htop]",
		"#!/bin/sh\necho hi":                     "#!/bin/sh\necho hi",
		"#include\nhttps://example.com/a.yaml":   "#include\nhttps://example.com/a.yaml",
		"Content-Type: multipart/mixed; b=x\n\n": "Content-Type: multipart/mixed; b=x\n\n",
		"## template: jinja\n#cloud-config\n":    "## template: jinja\n#cloud-config\n",
		"#upstart-job\nstart on startup":         "#upstart-job\nstart on startup",
		"\ufeff#!/bin/sh\necho hi":               "\ufeff#!/bin/sh\necho hi",
		"\n\n#cloud-config\npackages: [htop]":    "\n\n#cloud-config\npackages: [htop]",
	}
	for in, want := range cases {
		if got := withFormat(in); got != want {
			t.Errorf("withFormat(%q) = %q, want %q", in, got, want)
		}
	}
}
