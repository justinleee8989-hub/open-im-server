package config

import "testing"

func TestThirdConfigLoadsMaxUploadSize(t *testing.T) {
	var third Third
	if err := Load("../../../config", "openim-rpc-third.yml", "IMENV_OPENIM_RPC_THIRD", &third); err != nil {
		t.Fatal(err)
	}
	if third.Object.MaxUploadSize != 0 {
		t.Fatalf("sample config maxUploadSize = %d; want 0 (the default)", third.Object.MaxUploadSize)
	}
	t.Setenv("IMENV_OPENIM_RPC_THIRD_OBJECT_MAXUPLOADSIZE", "1048576")
	if err := Load("../../../config", "openim-rpc-third.yml", "IMENV_OPENIM_RPC_THIRD", &third); err != nil {
		t.Fatal(err)
	}
	if third.Object.MaxUploadSize != 1048576 {
		t.Fatalf("env override maxUploadSize = %d", third.Object.MaxUploadSize)
	}
}
