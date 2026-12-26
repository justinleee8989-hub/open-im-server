package config

import "testing"

func TestThirdConfigLoadsMaxUploadSizeFromEnv(t *testing.T) {
	t.Setenv("IMENV_OPENIM_RPC_THIRD_OBJECT_MAXUPLOADSIZE", "1048576")
	var third Third
	if err := Load("../../../config", "openim-rpc-third.yml", "IMENV_OPENIM_RPC_THIRD", &third); err != nil {
		t.Fatal(err)
	}
	if third.Object.MaxUploadSize != 1048576 {
		t.Fatalf("env override maxUploadSize = %d", third.Object.MaxUploadSize)
	}
}
