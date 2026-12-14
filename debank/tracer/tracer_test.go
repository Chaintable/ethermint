package tracer

import (
	"strings"
	"testing"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/vm"
	"github.com/ethereum/go-ethereum/eth/tracers"
	"github.com/stretchr/testify/require"
	dtypes "github.com/tharsis/ethermint/debank/types"
	evmtypes "github.com/tharsis/ethermint/x/evm/types"
)

func testAddress(value byte) *common.Address {
	address := common.BytesToAddress([]byte{value})
	return &address
}

func TestFailedParentRoutesWholeSubtreeToErrorTraces(t *testing.T) {
	grandchild := callFrame{Type: vm.CALL, To: testAddress(3), Error: vm.ErrOutOfGas.Error()}
	child := callFrame{
		Type:  vm.CALL,
		To:    testAddress(2),
		Calls: []callFrame{grandchild},
		Logs:  []dtypes.Event{{Address: "0x02", LogIndex: 7}},
	}
	root := callFrame{
		Type:  vm.CALL,
		To:    testAddress(1),
		Error: vm.ErrExecutionReverted.Error(),
		Calls: []callFrame{child},
	}

	tracer := NewCallTracer(&tracers.Context{TxHash: common.HexToHash("0x1")})
	tracer.callstack = []callFrame{root}
	tracer.CaptureTxEnd(0)

	if len(tracer.traces) != 0 || len(tracer.errorTraces) != 3 {
		t.Fatalf("traces/error_traces = %d/%d, want 0/3", len(tracer.traces), len(tracer.errorTraces))
	}
	findTrace := func(address *common.Address) dtypes.Trace {
		want := strings.ToLower(address.Hex())
		for _, trace := range tracer.errorTraces {
			if trace.To == want {
				return trace
			}
		}
		t.Fatalf("error trace to %s not found", want)
		return dtypes.Trace{}
	}
	if got := findTrace(testAddress(1)).Error; got != vm.ErrExecutionReverted.Error() {
		t.Errorf("root error = %q", got)
	}
	if got := findTrace(testAddress(2)).Error; got != "parent call failed" {
		t.Errorf("successful descendant error = %q", got)
	}
	if got := findTrace(testAddress(3)).Error; got != vm.ErrOutOfGas.Error() {
		t.Errorf("failed descendant error = %q", got)
	}
	if len(tracer.logs) != 0 || len(tracer.errorLogs) != 1 {
		t.Errorf("logs/error_logs = %d/%d, want 0/1", len(tracer.logs), len(tracer.errorLogs))
	}
}

func TestFailedBranchDoesNotMoveSuccessfulSibling(t *testing.T) {
	failedDescendant := callFrame{Type: vm.CALL, To: testAddress(3)}
	failedChild := callFrame{
		Type:  vm.CALL,
		To:    testAddress(2),
		Error: vm.ErrExecutionReverted.Error(),
		Calls: []callFrame{failedDescendant},
	}
	successfulChild := callFrame{Type: vm.CALL, To: testAddress(4)}
	root := callFrame{
		Type:  vm.CALL,
		To:    testAddress(1),
		Calls: []callFrame{failedChild, successfulChild},
	}

	tracer := NewCallTracer(&tracers.Context{TxHash: common.HexToHash("0x2")})
	tracer.callstack = []callFrame{root}
	tracer.CaptureTxEnd(0)

	if len(tracer.traces) != 2 || len(tracer.errorTraces) != 2 {
		t.Fatalf(
			"traces/error_traces = %d/%d, want 2/2",
			len(tracer.traces),
			len(tracer.errorTraces),
		)
	}
	if got := findTraceError(t, tracer.traces, testAddress(4)); got != "" {
		t.Errorf("successful sibling error = %q, want empty", got)
	}
	if got := findTraceError(t, tracer.errorTraces, testAddress(3)); got != "parent call failed" {
		t.Errorf("failed descendant error = %q, want parent call failed", got)
	}
}

func TestAllSuccessNoErrorTraces(t *testing.T) {
	child := callFrame{
		Type: vm.CALL,
		To:   testAddress(2),
		Logs: []dtypes.Event{{Address: "0x02", LogIndex: 1}},
	}
	root := callFrame{Type: vm.CALL, To: testAddress(1), Calls: []callFrame{child}}

	tracer := NewCallTracer(&tracers.Context{TxHash: common.HexToHash("0x3")})
	tracer.callstack = []callFrame{root}
	tracer.CaptureTxEnd(0)

	if len(tracer.traces) != 2 || len(tracer.errorTraces) != 0 {
		t.Fatalf(
			"traces/error_traces = %d/%d, want 2/0",
			len(tracer.traces),
			len(tracer.errorTraces),
		)
	}
	if len(tracer.logs) != 1 || len(tracer.errorLogs) != 0 {
		t.Fatalf(
			"events/error_events = %d/%d, want 1/0",
			len(tracer.logs),
			len(tracer.errorLogs),
		)
	}
}

func findTraceError(t *testing.T, traces []dtypes.Trace, address *common.Address) string {
	t.Helper()
	want := strings.ToLower(address.Hex())
	for _, trace := range traces {
		if trace.To == want {
			return trace.Error
		}
	}
	t.Fatalf("trace to %s not found", want)
	return ""
}

func TestReplayResultLogOrderAndOuterRollback(t *testing.T) {
	hash := common.HexToHash("0x1234")
	tr := NewCallTracer(&tracers.Context{TxHash: hash})
	tr.callstack = []callFrame{{
		Type: vm.CALL,
		Logs: []dtypes.Event{{Position: 0, LogIndex: 10}, {Position: 2, LogIndex: 12}},
		Calls: []callFrame{{
			Type:             vm.CALL,
			PosInParentTrace: 1,
			Logs:             []dtypes.Event{{LogIndex: 11}},
		}},
	}}
	tr.CaptureTxEnd(0)
	ok, err := tr.ReplayResult("")
	if err != nil || len(ok.Events) != 3 {
		t.Fatalf("success logs: %v, %v", ok.Events, err)
	}
	for i, l := range ok.Events {
		if l.LogIndex != int64(i+10) {
			t.Errorf("log[%d] index %d", i, l.LogIndex)
		}
	}
	failed, err := tr.ReplayResult("exceeds block gas limit")
	if err != nil || len(failed.Traces) != 0 || len(failed.Events) != 0 || len(failed.ErrorEvents) != 3 || len(failed.ErrorTraces) != 2 {
		t.Fatalf("outer rollback: %+v, %v", failed, err)
	}
	if failed.ErrorTraces[0].Error != "exceeds block gas limit" || failed.ErrorTraces[1].Error != "parent call failed" {
		t.Fatalf("errors: %+v", failed.ErrorTraces)
	}
	for _, l := range failed.ErrorEvents {
		if l.LogIndex != 0 {
			t.Fatalf("rolled-back log has index %d", l.LogIndex)
		}
	}
}

func TestReplayRolledBackCreate(t *testing.T) {
	for _, failure := range []string{"exceeds block gas limit", evmtypes.ErrPostTxProcessing.Error()} {
		t.Run(failure, func(t *testing.T) {
			addr := testAddress(1)
			tr := NewCallTracer(&tracers.Context{})
			tr.callstack = []callFrame{{Type: vm.CREATE, To: addr, Output: []byte{0x60, 0x2a}}}
			tr.OnStateSet(*addr, common.Hash{}, []byte{1})
			tr.CaptureTxEnd(0)

			executed, err := tr.ReplayResult("")
			require.NoError(t, err)
			require.Equal(t, []string{strings.ToLower(addr.Hex())}, executed.StorageContracts)
			require.Equal(t, "0x602a", executed.Traces[0].Output.String())

			rolledBack, err := tr.ReplayResult(failure)
			require.NoError(t, err)
			require.Empty(t, rolledBack.StorageContracts)
			require.Empty(t, rolledBack.Traces)
			require.Len(t, rolledBack.ErrorTraces, 1)
			root := rolledBack.ErrorTraces[0]
			require.Equal(t, failure, root.Error)
			require.Equal(t, common.Address{}.Hex(), root.To)
			require.Equal(t, "0x", root.Output.String())
		})
	}
}

func TestReplayPreservesCreateRevertData(t *testing.T) {
	tr := NewCallTracer(&tracers.Context{})
	frame := callFrame{Type: vm.CREATE, To: testAddress(1)}
	frame.processOutput([]byte{0xde, 0xad}, vm.ErrExecutionReverted, true)
	tr.callstack = []callFrame{frame}
	tr.CaptureTxEnd(0)

	result, err := tr.ReplayResult(vm.ErrExecutionReverted.Error())
	require.NoError(t, err)
	require.Len(t, result.ErrorTraces, 1)
	require.Equal(t, vm.ErrExecutionReverted.Error(), result.ErrorTraces[0].Error)
	require.Equal(t, common.Address{}.Hex(), result.ErrorTraces[0].To)
	require.Equal(t, "0xdead", result.ErrorTraces[0].Output.String())
}
