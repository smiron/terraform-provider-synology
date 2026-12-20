package filestation_test

import (
	"bytes"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strconv"
	"strings"
	"testing"

	r "github.com/hashicorp/terraform-plugin-testing/helper/resource"
	"github.com/hashicorp/terraform-plugin-testing/plancheck"
	"github.com/hashicorp/terraform-plugin-testing/terraform"
	"github.com/kdomanski/iso9660"
	"github.com/synology-community/terraform-provider-synology/synology/acctest"
	"github.com/synology-community/terraform-provider-synology/synology/webapi/webapitest"
)

const isoAddr = "synology_filestation_iso.seed"

func isoConfig(s *webapitest.Server, extra string) string {
	return s.ProviderConfig() + fmt.Sprintf(`
resource "synology_filestation_iso" "seed" {
  path        = "/iso/seed.iso"
  volume_name = "SEED"
  files = [
    { path = "/hello.txt", content = "hello" },
    { path = "/logo.bin", content_base64 = %q },
  ]
  %s
}
`, base64.StdEncoding.EncodeToString([]byte{0x00, 0xff, 0x7f}), extra)
}

func TestIso_BuildsTextAndBinaryFilesAndReportsTheImage(t *testing.T) {
	s := webapitest.New(t)
	fs := newFileStore(s)

	r.UnitTest(t, r.TestCase{
		ProtoV6ProviderFactories: acctest.UnitProviderFactories(),
		Steps: []r.TestStep{
			{
				Config: isoConfig(s, ""),
				Check: func(st *terraform.State) error {
					uploads := fs.uploaded()
					if len(uploads) != 1 {
						return fmt.Errorf("have %d uploads, want 1", len(uploads))
					}
					image := []byte(uploads[0])
					sum := md5.Sum(image)
					a := st.RootModule().Resources[isoAddr].Primary.Attributes
					if a["md5"] != hex.EncodeToString(sum[:]) {
						return fmt.Errorf("md5 = %s, want that of the uploaded image", a["md5"])
					}
					if a["size"] != strconv.Itoa(len(image)) {
						return fmt.Errorf("size = %s, want %d", a["size"], len(image))
					}
					files, err := isoFiles(image)
					if err != nil {
						return err
					}
					if files["hello.txt"] != "hello" || files["logo.bin"] != "\x00\xff\x7f" {
						return fmt.Errorf("image holds %q", files)
					}
					return nil
				},
			},
			{
				// Nothing about the image changes: it is not built again.
				Config: isoConfig(s, "overwrite = false"),
				ConfigPlanChecks: r.ConfigPlanChecks{PreApply: []plancheck.PlanCheck{
					plancheck.ExpectResourceAction(isoAddr, plancheck.ResourceActionUpdate),
				}},
				Check: func(*terraform.State) error {
					if n := len(fs.uploaded()); n != 1 {
						return fmt.Errorf("have %d uploads, want still 1", n)
					}
					return nil
				},
			},
		},
	})
}

// isoFiles reads the files at the root of an ISO image, by lower-case name.
func isoFiles(image []byte) (map[string]string, error) {
	img, err := iso9660.OpenImage(bytes.NewReader(image))
	if err != nil {
		return nil, err
	}
	root, err := img.RootDir()
	if err != nil {
		return nil, err
	}
	children, err := root.GetChildren()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, c := range children {
		if c.IsDir() {
			continue
		}
		b, err := io.ReadAll(c.Reader())
		if err != nil {
			return nil, err
		}
		out[strings.ToLower(c.Name())] = string(b)
	}
	return out, nil
}
