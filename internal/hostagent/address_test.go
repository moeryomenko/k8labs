package hostagent

import "testing"

func TestKindNetworkAddress(t *testing.T) {
	raw := []byte(`[{"subnets":[{"subnet":"10.89.0.0/24","gateway":"10.89.0.1"}]}]`)
	for _, tc := range []struct{ input, want string }{{"", "10.89.0.2"}, {"10.89.0.77", "10.89.0.77"}} {
		got, err := Address(raw, tc.input)
		if err != nil || got != tc.want {
			t.Fatalf("got %q err %v", got, err)
		}
	}

	for _, bad := range []string{"10.89.0.0", "10.89.0.255", "10.89.0.1", "127.0.0.1", "10.90.0.1", "::1"} {
		if _, err := Address(raw, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
}

func TestKindNetworkReservedAndTinySubnets(t *testing.T) {
	for _, raw := range []string{
		`[{"subnets":[{"subnet":"10.89.0.0/24","gateway":"10.89.0.0"}]}]`,
		`[{"subnets":[{"subnet":"10.89.0.0/24","gateway":"10.89.0.255"}]}]`,
		`[{"subnets":[{"subnet":"10.89.0.0/31","gateway":"10.89.0.0"}]}]`,
		`[{"subnets":[{"subnet":"10.89.0.0/30","gateway":"10.89.0.2"}]}]`,
	} {
		if _, err := Address([]byte(raw), ""); err == nil {
			t.Fatalf("accepted reserved address in %s", raw)
		}
	}
}
