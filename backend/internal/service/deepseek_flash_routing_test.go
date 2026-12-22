//go:build unit

package service

import (
	"context"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	"github.com/stretchr/testify/require"
)

func deepSeekFlashPool(groupID int64) []Account {
	var accounts []Account
	for i, priority := range []int{50, 40, 60} {
		id := int64(i + 1)
		accounts = append(accounts, Account{
			ID: id, Platform: PlatformDeepSeek, Type: AccountTypeAPIKey, Status: StatusActive,
			Schedulable: true, Priority: priority, Concurrency: 5,
			AccountGroups: []AccountGroup{{AccountID: id, GroupID: groupID}},
			Credentials:   map[string]any{"base_url": "https://custom.example/v1"},
		})
	}
	accounts[0].Credentials["base_url"] = "https://api.deepseek.com"
	return accounts
}

func TestDeepSeekFlashPriority(t *testing.T) {
	for _, tc := range []struct {
		name, model string
		sticky      int64
		excluded    map[int64]struct{}
		cooling     bool
		want        int64
	}{
		{"new session outside top K", "deepseek-flash-1214", 0, nil, false, 2},
		{"official session", DeepSeekFlash1214Alias, 1, nil, false, 2},
		{"legacy", "deepseek-v4-flash", 1, nil, false, 2},
		{"cooling", "deepseek-flash", 3, nil, true, 1},
		{"excluded", "deepseek-v4.1-flash", 3, map[int64]struct{}{2: {}}, false, 1},
		{"pro keeps sticky", "deepseek-v4-pro", 1, nil, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			groupID := int64(20)
			accounts := deepSeekFlashPool(groupID)
			if tc.cooling {
				until := time.Now().Add(time.Minute)
				accounts[1].RateLimitResetAt = &until
			}
			cfg := &config.Config{}
			cfg.Gateway.OpenAIWS.LBTopK = 1
			cfg.Gateway.OpenAIWS.SchedulerScoreWeights.Load = 1
			svc := &OpenAIGatewayService{
				cfg:         cfg,
				accountRepo: stubOpenAIAccountRepo{accounts: accounts},
				cache:       &stubGatewayCache{sessionBindings: map[string]int64{"openai:test": tc.sticky}},
				concurrencyService: NewConcurrencyService(stubConcurrencyCache{
					loadMap: map[int64]*AccountLoadInfo{2: {AccountID: 2, LoadRate: 80}},
				}),
			}
			got, _, err := svc.SelectAccountWithSchedulerForPlatform(context.Background(), PlatformDeepSeek, &groupID, "", "test", tc.model, tc.excluded, OpenAIUpstreamTransportAny)
			require.NoError(t, err)
			require.True(t, got.Acquired)
			got.ReleaseFunc()
			require.Equal(t, tc.want, got.Account.ID)
		})
	}
}

func TestDeepSeekFlashPriorityRecovery(t *testing.T) {
	for _, path := range []string{"chat", "messages", "messages-no-batch"} {
		t.Run(path, func(t *testing.T) {
			groupID := int64(29)
			repo := stubOpenAIAccountRepo{accounts: deepSeekFlashPool(groupID)}
			cache := &stubGatewayCache{sessionBindings: map[string]int64{"openai:test": 1, "test": 1}}
			slots := map[int64]bool{1: true, 2: true, 3: true}
			concurrency := NewConcurrencyService(stubConcurrencyCache{acquireResults: slots})
			cfg := &config.Config{}
			cfg.Gateway.Scheduling.LoadBatchEnabled = path == "messages"
			chat := &OpenAIGatewayService{accountRepo: repo, cache: cache, concurrencyService: concurrency}
			native := &GatewayService{
				cfg: cfg, accountRepo: repo, cache: cache, concurrencyService: concurrency,
				groupRepo: &mockGroupRepoForGateway{groups: map[int64]*Group{groupID: {ID: groupID, Platform: PlatformDeepSeek}}},
			}
			check := func(want int64, wait bool) {
				t.Helper()
				var got *AccountSelectionResult
				var err error
				if path == "chat" {
					got, _, err = chat.SelectAccountWithSchedulerForPlatform(context.Background(), PlatformDeepSeek, &groupID, "", "test", DeepSeekFlash1214Alias, nil, OpenAIUpstreamTransportAny)
				} else {
					got, err = native.SelectAccountWithLoadAwareness(context.Background(), &groupID, "test", DeepSeekFlash1214Alias, nil, "", 0)
				}
				require.NoError(t, err)
				require.Equal(t, want, got.Account.ID)
				require.Equal(t, wait, got.WaitPlan != nil)
				require.Equal(t, !wait, got.Acquired)
				if got.Acquired {
					got.ReleaseFunc()
				}
			}
			check(2, false)
			slots[2] = false
			check(1, false)
			slots[1] = false
			check(3, false)
			slots[3] = false
			check(2, true)
			slots[2] = true
			check(2, false)
			slots[1], slots[3] = true, true
			repo.accounts[0].Priority = repo.accounts[1].Priority
			check(2, false)
			repo.accounts[0].Priority = 30
			check(1, false)
		})
	}
}
