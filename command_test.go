package main

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/MixinNetwork/mixin/common"
	"github.com/MixinNetwork/mixin/crypto"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli/v3"
)

func runCommand(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	cmd := newCommand()
	cmd.Writer = &output
	err := cmd.Run(t.Context(), append([]string{cmd.Name}, args...))
	return output.String(), err
}

func TestCommandReturnsWriteError(t *testing.T) {
	reader, writer := io.Pipe()
	require.NoError(t, reader.Close())
	cmd := newCommand()
	cmd.Writer = writer
	err := cmd.Run(t.Context(), []string{"mixin", "createaddress"})
	require.ErrorIs(t, err, io.ErrClosedPipe)
}

func TestGlobalFlags(t *testing.T) {
	for _, test := range []struct {
		env  string
		args []string
		node string
	}{
		{"", []string{"mixin", "kernel", "--dir", "data"}, "http://127.0.0.1:6860"},
		{"http://env", []string{"mixin", "-d", "data", "k"}, "http://env"},
		{"http://env", []string{"mixin", "-n", "http://node", "k", "-d", "data"}, "http://node"},
	} {
		t.Setenv("MIXIN_KERNEL_RPC", test.env)
		cmd := newCommand()
		var dir, node string
		cmd.Command("kernel").Action = func(_ context.Context, c *cli.Command) error {
			dir, node = c.String("dir"), c.String("node")
			return nil
		}
		require.NoError(t, cmd.Run(t.Context(), test.args))
		require.Equal(t, "data", dir)
		require.Equal(t, test.node, node)
	}
}

func TestRPCCommandCancellation(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{36}, 64))
	view, spend := account.PrivateViewKey.String(), account.PrivateSpendKey.String()
	hash := crypto.Blake3Hash([]byte("input")).String()
	for _, args := range [][]string{
		{"getinfo"},
		{"buildrawtransaction", "--view", view, "--spend", spend, "--asset", common.XINAssetId.String(),
			"--inputs", hash + ":0", "--outputs", account.String() + ":1"},
		{"signrawtransaction", "--raw", `{"version":5,"inputs":[{"hash":"` + hash + `"}]}`, "--key", view + spend},
		{"buildnodepledgetransaction", "--view", view, "--spend", spend,
			"--signer", account.String(), "--payee", account.String(), "--input", hash},
	} {
		t.Run(args[0], func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			err := newCommand().Run(ctx, append([]string{"mixin", "--node", "http://127.0.0.1:0"}, args...))
			require.ErrorIs(t, err, context.Canceled)
		})
	}
}

func TestSignTransactionKeyFlags(t *testing.T) {
	cmd := newCommand()
	var keys []string
	cmd.Command("signrawtransaction").Action = func(_ context.Context, c *cli.Command) error {
		keys = c.StringSlice("key")
		return nil
	}
	require.NoError(t, cmd.Run(t.Context(), []string{"mixin", "signrawtransaction", "--key", "one, two", "--key", "three"}))
	require.Equal(t, []string{"one", "two", "three"}, keys)
}

func TestCreateAddressRejectsMalformedPrivateKeys(t *testing.T) {
	for _, name := range []string{"view", "spend"} {
		for _, key := range []string{"01", strings.Repeat("01", 33), strings.Repeat("ff", 32)} {
			t.Run(name+"/"+key, func(t *testing.T) {
				_, err := runCommand(t, "createaddress", "--"+name, key)
				require.Error(t, err)
			})
		}
	}
}

func TestCreateAddressUsesExactPrivateKeys(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{31}, 64))
	args := []string{"createaddress", "--view", account.PrivateViewKey.String(), "--spend", account.PrivateSpendKey.String()}
	output, err := runCommand(t, args...)
	require.NoError(t, err)
	expected := "address:\t" + account.String() + "\n" +
		"view key:\t" + account.PrivateViewKey.String() + "\n" +
		"spend key:\t" + account.PrivateSpendKey.String() + "\n"
	require.Equal(t, expected, output)
	args = append(args, "--prefix", "impossible")
	_, err = runCommand(t, args...)
	require.ErrorContains(t, err, "does not match")
}

func TestSignTransactionPreservesReferencesAndWithdrawal(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{32}, 64))
	funding := common.NewTransactionV5(common.XINAssetId)
	funding.AddInput(crypto.Blake3Hash([]byte("funding")), 0)
	funding.AddScriptOutput([]*common.Address{&account}, common.NewThresholdScript(1), common.NewInteger(1), bytes.Repeat([]byte{33}, 64))
	utxo := funding.AsVersioned().UnspentOutputs()[0]
	reference := crypto.Blake3Hash([]byte("reference"))
	withdrawal := &common.WithdrawalData{Address: "destination", Tag: "memo"}
	raw, err := json.Marshal(map[string]any{
		"version":    common.TxVersionHashSignature,
		"asset":      common.XINAssetId,
		"inputs":     []any{map[string]any{"hash": utxo.Hash, "index": utxo.Index, "keys": utxo.Keys, "mask": utxo.Mask}},
		"outputs":    []any{map[string]any{"type": common.OutputTypeWithdrawalSubmit, "amount": common.NewInteger(1), "withdrawal": withdrawal}},
		"references": []crypto.Hash{reference},
	})
	require.NoError(t, err)
	output, err := runCommand(t, "signrawtransaction", "--raw", string(raw), "--key", account.PrivateViewKey.String()+account.PrivateSpendKey.String())
	require.NoError(t, err)
	payload, err := hex.DecodeString(strings.TrimSpace(output))
	require.NoError(t, err)
	ver, err := common.UnmarshalVersionedTransaction(payload)
	require.NoError(t, err)
	require.Equal(t, []crypto.Hash{reference}, ver.References)
	require.Equal(t, withdrawal, ver.Outputs[0].Withdrawal)
	require.True(t, utxo.Keys[0].Verify(ver.PayloadHash(), *ver.SignaturesMap[0][0]))
}

func TestBuildRawTransactionRejectsInvalidIndexAndAmount(t *testing.T) {
	account := common.NewAddressFromSeed(bytes.Repeat([]byte{34}, 64))
	hash := crypto.Blake3Hash([]byte("input"))
	for _, test := range []struct{ index, amount string }{{"-1", "1"}, {"1025", "1"}, {"65535", "1"}, {"65536", "1"}, {"0", "invalid"}, {"0", "-1"}} {
		t.Run(test.index+"/"+test.amount, func(t *testing.T) {
			_, err := runCommand(t, "buildrawtransaction", "--view", account.PrivateViewKey.String(), "--spend", account.PrivateSpendKey.String(),
				"--asset", common.XINAssetId.String(), "--inputs", hash.String()+":"+test.index, "--outputs", account.String()+":"+test.amount)
			require.Error(t, err)
		})
	}
}

func TestSignTransactionRejectsInvalidConstruction(t *testing.T) {
	key := crypto.NewKeyFromSeed(bytes.Repeat([]byte{35}, 64)).Public()
	for _, test := range []struct{ name, fields string }{
		{"index", `"inputs":[{"index":1025}]`},
		{"null account", `"outputs":[{"accounts":[null]}]`},
		{"null key", `"outputs":[{"keys":[null]}]`},
		{"input count", `"inputs":[` + strings.TrimSuffix(strings.Repeat(`{},`, common.SliceCountLimit+1), ",") + `]`},
		{"output count", `"outputs":[` + strings.TrimSuffix(strings.Repeat(`{},`, common.SliceCountLimit+1), ",") + `]`},
		{"references", `"references":[` + strings.TrimSuffix(strings.Repeat(`"`+(crypto.Hash{}).String()+`",`, common.ReferencesCountLimit+1), ",") + `]`},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := `{"version":5,` + test.fields + `}`
			_, err := runCommand(t, "signrawtransaction", "--raw", raw)
			require.Error(t, err)
		})
	}
	for _, data := range []string{
		`{"inputs":[{"keys":[null],"mask":"` + key.String() + `"}]}`,
		`{"inputs":[{"keys":["` + key.String() + `"]}]}`,
	} {
		var raw signerInput
		require.NoError(t, json.Unmarshal([]byte(data), &raw))
		_, err := raw.ReadUTXOKeys(crypto.Hash{}, 0)
		require.Error(t, err)
	}
}
