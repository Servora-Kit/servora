package s3

import (
	"testing"

	s3pb "github.com/Servora-Kit/servora/api/go/servora/infra/s3/v1"
)

func TestObjectURLEscapesKeyOnce(t *testing.T) {
	for _, tc := range []struct {
		name      string
		pathStyle bool
		want      string
	}{
		{"path", true, "https://storage.example:8443/base%2Fpath%2F/media/dir//a%20b/%E7%8C%AB%25%23.png"},
		{"virtual-host", false, "https://media.storage.example:8443/base%2Fpath%2F/dir//a%20b/%E7%8C%AB%25%23.png"},
	} {
		for _, suffix := range []string{"", "?rev=1", "#preview", "?rev=1/#preview/"} {
			t.Run(tc.name+"/"+suffix, func(t *testing.T) {
				client, cleanup, err := New(&s3pb.S3{
					Endpoint:        "https://internal.example",
					PublicEndpoint:  "https://storage.example:8443/base%2Fpath%2F/" + suffix,
					Bucket:          "media",
					UsePathStyle:    &tc.pathStyle,
					AccessKeyId:     "test",
					SecretAccessKey: "test",
				})
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(cleanup)
				if got, want := client.ObjectURL("/dir//a b/猫%#.png"), tc.want+suffix; got != want {
					t.Fatalf("ObjectURL = %q, want %q", got, want)
				}
			})
		}
	}
}
