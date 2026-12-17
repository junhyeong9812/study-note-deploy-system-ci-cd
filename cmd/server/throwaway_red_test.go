package main

// 버림 테스트 — PR 검사가 빨강이 되는지 보려고 일부러 늘 실패한다. 병합하지 않는다.

import "testing"

func TestThrowawayRed(t *testing.T) {
	expectedValue := 1
	actualValue := 2
	if actualValue != expectedValue {
		t.Fatalf("ThrowawayRed: 일부러 실패하는 버림 테스트 — 바란 값 %d, 받은 값 %d", expectedValue, actualValue)
	}
}
