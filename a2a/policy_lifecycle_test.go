package a2a

import (
	"context"
	"testing"
)

func TestDisableChannelRemovesPolicyFromEnabledSet(t *testing.T) {
	ctx := context.Background()
	store, err := OpenPolicyStore(t.TempDir(), "adam-n200")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	policy := runtimeCutoverPolicy()
	policy.AutoDelegateEnabled = true
	if err := store.Save(ctx, policy, "manager"); err != nil {
		t.Fatal(err)
	}
	if policies, err := store.ListEnabled(ctx); err != nil || len(policies) != 1 {
		t.Fatalf("enabled policies before disable = %+v err=%v", policies, err)
	}

	disabled, err := store.DisableChannel(ctx, policy.GuildID, policy.ChannelID, "system:target-deleted")
	if err != nil || !disabled {
		t.Fatalf("DisableChannel disabled/error = %v/%v, want true/nil", disabled, err)
	}
	if policies, err := store.ListEnabled(ctx); err != nil || len(policies) != 0 {
		t.Fatalf("enabled policies after disable = %+v err=%v", policies, err)
	}
	got, err := store.Get(ctx, policy.GuildID, policy.ChannelID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Enabled || got.Discoverable || got.AutoDelegateEnabled {
		t.Fatalf("disabled policy retained dynamic flags: %+v", got)
	}
}
