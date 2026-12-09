package profile

import "testing"

func TestAvatarRejectsExternalURLs(t *testing.T) {
	for _, value := range []string{"https://example.com:65535/a.png", "http://[2001:db8::1]/a", "file:///tmp/file", "/api/files/another", ""} {
		in := sampleIdentity()
		in.AvatarFileID = &value
		if _, err := in.normalize(); err == nil {
			t.Errorf("accepted avatar identifier %q", value)
		}
	}
}
