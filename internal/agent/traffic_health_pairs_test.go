package agent

// 헬스로 세는 호출자 · 서비스 쌍 — 기준: requirement-spec.md(health-check-traffic-class) 1절의 일곱 쌍 표 · 2절 불변식 1~4 · 5절, 통신 규약 3.6 · 4.3.
//
// 정한 계약:
//   - 지금의 "어디서나 헬스로 인정하는 호출자"(alert · ci-agent · loopback) 밖에, 아래 일곱 (부른 쪽 · 불린 서비스 · 경로) 쌍을 health 로 센다:
//     backend → llm-wrapper /health · admin → llm-wrapper /health · admin → observe /health · admin → backend /api/health/dependencies ·
//     admin → alert /health · admin → ci-master /health · front → alert /health.
//   - 불변식 1: 표에 없는 쌍은 지금과 같은 갈래(request) — 부른 쪽만 같거나, 서비스만 같거나, 경로만 같은 것 모두.
//   - 불변식 2: 호출자 alert · ci-agent · loopback 의 헬스 줄은 그대로 health.
//   - 불변식 3: 메서드는 GET · HEAD 뿐 · 경로는 글자가 정확히 같아야 함(끝의 / · 물음표 뒤가 붙으면 아님) · 판정 차례 health → stream → request.
//   - 4.3: health 묶음은 count · status 에 들고 buckets 는 모두 0 · max_ms 는 null · 요청별 줄에 없다 — 같은 쌍의 request 묶음과 따로 선다.

import (
	"fmt"
	"reflect"
	"testing"
)

type healthCallerPair struct {
	caller, service, path string
}

// healthCallerPairs — 명세 1절의 표 그대로.
var healthCallerPairs = []healthCallerPair{
	{"backend", "llm-wrapper", "/health"},
	{"admin", "llm-wrapper", "/health"},
	{"admin", "observe", "/health"},
	{"admin", "backend", "/api/health/dependencies"},
	{"admin", "alert", "/health"},
	{"admin", "ci-master", "/health"},
	{"front", "alert", "/health"},
}

func (pair healthCallerPair) label() string {
	return fmt.Sprintf("%s→%s %s", pair.caller, pair.service, pair.path)
}

func pairAccess(caller, service, method, path string) accessLine {
	return defaultAccess().with(func(line *accessLine) {
		line.caller, line.service, line.method, line.path = caller, service, method, path
	})
}

// classOfLine — 읽는 쪽의 함수로 줄 하나의 갈래를 본다(줄이 읽히지 않으면 실패).
func classOfLine(t *testing.T, text string) string {
	t.Helper()
	kind, record := classifyTrafficLine([]byte(text))
	if kind != trafficUnitLine || record == nil {
		t.Fatalf("줄이 읽히지 않았다(kind %d): %s", kind, text)
	}
	return record.class
}

type classExpectation struct {
	label string
	text  string
	class string
}

func requireClasses(t *testing.T, cases []classExpectation) {
	t.Helper()
	for _, testCase := range cases {
		t.Run(testCase.label, func(t *testing.T) {
			if class := classOfLine(t, testCase.text); class != testCase.class {
				t.Errorf("갈래 %q (기대 %q): %s", class, testCase.class, testCase.text)
			}
		})
	}
}

// 일곱 쌍은 GET · HEAD 모두 health.
func TestHealthCallerPairsAreHealth(t *testing.T) {
	defer failOnPanic(t)
	cases := []classExpectation{}
	for _, pair := range healthCallerPairs {
		for _, method := range []string{"GET", "HEAD"} {
			cases = append(cases, classExpectation{method + " " + pair.label(), pairAccess(pair.caller, pair.service, method, pair.path).text(), "health"})
		}
	}
	requireClasses(t, cases)
}

// 불변식 1 — 표에 없는 쌍은 request.
func TestPairsOutsideTheTableStayRequest(t *testing.T) {
	defer failOnPanic(t)
	cases := []classExpectation{
		// 명세에 적힌 예
		{"backend→front /", pairAccess("backend", "front", "GET", "/").text(), "request"},
		{"front→front / (방문)", pairAccess("front", "front", "GET", "/").text(), "request"},
		{"admin→backend /actuator/health", pairAccess("admin", "backend", "GET", "/actuator/health").text(), "request"},
		{"backend→alert /health", pairAccess("backend", "alert", "GET", "/health").text(), "request"},
		// 표에서 끌어낸 것 — 부른 쪽만 같거나 서비스만 같거나 경로만 같음
		{"backend→observe /health", pairAccess("backend", "observe", "GET", "/health").text(), "request"},
		{"backend→ci-master /health", pairAccess("backend", "ci-master", "GET", "/health").text(), "request"},
		{"backend→backend /actuator/health", pairAccess("backend", "backend", "GET", "/actuator/health").text(), "request"},
		{"backend→backend /api/health/dependencies", pairAccess("backend", "backend", "GET", "/api/health/dependencies").text(), "request"},
		{"front→llm-wrapper /health", pairAccess("front", "llm-wrapper", "GET", "/health").text(), "request"},
		{"front→observe /health", pairAccess("front", "observe", "GET", "/health").text(), "request"},
		{"front→backend /api/health/dependencies", pairAccess("front", "backend", "GET", "/api/health/dependencies").text(), "request"},
		{"front→backend /actuator/health", pairAccess("front", "backend", "GET", "/actuator/health").text(), "request"},
		{"admin→front /", pairAccess("admin", "front", "GET", "/").text(), "request"},
		{"admin→admin /api/health", pairAccess("admin", "admin", "GET", "/api/health").text(), "request"},
		{"admin→ci-agent /health", pairAccess("admin", "ci-agent", "GET", "/health").text(), "request"},
		{"observe→alert /health", pairAccess("observe", "alert", "GET", "/health").text(), "request"},
		{"llm-wrapper→alert /health", pairAccess("llm-wrapper", "alert", "GET", "/health").text(), "request"},
		{"ci-master→llm-wrapper /health", pairAccess("ci-master", "llm-wrapper", "GET", "/health").text(), "request"},
		// 쌍의 경로를 다른 쌍의 서비스에 — 경로 모음을 서비스와 떼어 보지 않는다
		{"admin→observe /api/health/dependencies", pairAccess("admin", "observe", "GET", "/api/health/dependencies").text(), "request"},
		{"admin→backend /health", pairAccess("admin", "backend", "GET", "/health").text(), "request"},
		{"backend→llm-wrapper /api/health/dependencies", pairAccess("backend", "llm-wrapper", "GET", "/api/health/dependencies").text(), "request"},
	}
	// outside · edge 가 부른 일곱 쌍의 서비스 · 경로
	for _, caller := range []string{"outside", "edge"} {
		for _, pair := range healthCallerPairs {
			cases = append(cases, classExpectation{caller + "→" + pair.service + " " + pair.path, pairAccess(caller, pair.service, "GET", pair.path).text(), "request"})
		}
	}
	requireClasses(t, cases)
}

// 불변식 2 — alert · ci-agent · loopback 의 헬스 줄은 그대로.
func TestExistingHealthCallersStayHealth(t *testing.T) {
	defer failOnPanic(t)
	healthPaths := map[string][]string{"front": {"/"}, "backend": {"/actuator/health", "/api/health/dependencies"}, "llm-wrapper": {"/health"},
		"alert": {"/health"}, "observe": {"/health"}, "admin": {"/api/health"}, "ci-master": {"/health"}, "ci-agent": {"/health"}}
	services := []string{"front", "backend", "llm-wrapper", "alert", "observe", "admin", "ci-master", "ci-agent"}
	cases := []classExpectation{}
	for _, caller := range []string{"alert", "ci-agent"} {
		for _, service := range services {
			for _, path := range healthPaths[service] {
				for _, method := range []string{"GET", "HEAD"} {
					cases = append(cases, classExpectation{fmt.Sprintf("%s %s→%s %s", method, caller, service, path), pairAccess(caller, service, method, path).text(), "health"})
				}
			}
		}
	}
	loopback := func(line accessLine, value string) string {
		text := line.text()
		return text[:len(text)-1] + `,"loopback":` + value + `}`
	}
	cases = append(cases,
		classExpectation{"loopback ci-agent /health", loopback(pairAccess("outside", "ci-agent", "GET", "/health"), "true"), "health"},
		classExpectation{"loopback ci-agent HEAD /health", loopback(pairAccess("outside", "ci-agent", "HEAD", "/health"), "true"), "health"},
		classExpectation{"loopback ci-master /health", loopback(pairAccess("outside", "ci-master", "GET", "/health"), "true"), "health"},
		classExpectation{"loopback 이 거짓인 outside→ci-agent /health", loopback(pairAccess("outside", "ci-agent", "GET", "/health"), "false"), "request"},
		classExpectation{"loopback ci-agent /health/", loopback(pairAccess("outside", "ci-agent", "GET", "/health/"), "true"), "request"},
		classExpectation{"loopback ci-agent POST /agent/ci", loopback(pairAccess("outside", "ci-agent", "POST", "/agent/ci"), "true"), "stream"},
	)
	requireClasses(t, cases)
}

// 불변식 3 — 일곱 쌍이라도 메서드 · 경로의 글자가 다르면 request, admin 의 SSE 는 stream.
func TestHealthCallerPairsKeepMethodPathAndOrder(t *testing.T) {
	defer failOnPanic(t)
	cases := []classExpectation{}
	for _, pair := range healthCallerPairs {
		cases = append(cases,
			classExpectation{"POST " + pair.label(), pairAccess(pair.caller, pair.service, "POST", pair.path).text(), "request"},
			classExpectation{"끝에 / " + pair.label(), pairAccess(pair.caller, pair.service, "GET", pair.path+"/").text(), "request"},
			classExpectation{"물음표 뒤 " + pair.label(), pairAccess(pair.caller, pair.service, "GET", pair.path+"?probe=1").text(), "request"},
		)
	}
	cases = append(cases,
		classExpectation{"admin→admin GET /api/traffic/stream", pairAccess("admin", "admin", "GET", "/api/traffic/stream").text(), "stream"},
		classExpectation{"outside→admin GET /api/traffic/stream", pairAccess("outside", "admin", "GET", "/api/traffic/stream").text(), "stream"},
		classExpectation{"admin→llm-wrapper GET /api/traffic/stream", pairAccess("admin", "llm-wrapper", "GET", "/api/traffic/stream").text(), "request"},
		classExpectation{"admin→ci-master POST /agent/ci(ci-master 의 경로 아님)", pairAccess("admin", "ci-master", "POST", "/agent/ci").text(), "request"},
	)
	requireClasses(t, cases)
}

// 4.3 — 일곱 쌍의 헬스 줄은 health 묶음으로: 수 · 상태는 세고 분포 0 · max_ms null · 요청별 줄 없음.
func TestHealthCallerPairSegmentsHaveNoDistribution(t *testing.T) {
	defer failOnPanic(t)
	lines := make([]string, len(healthCallerPairs))
	for index, pair := range healthCallerPairs {
		lines[index] = pairAccess(pair.caller, pair.service, "GET", pair.path).with(func(line *accessLine) {
			line.requestID = fmt.Sprintf("req-health-pair-%02d", index)
			line.ts = fmt.Sprintf("%d.000", 1764201600+int64(index)*30) // 줄마다 다른 30초 칸 — 묶음 하나 = 줄 하나
			line.requestTime = "0.250"
		}).text()
	}
	body, _, _ := cycleWith(t, lines...)
	if len(body.Segments) != len(healthCallerPairs) {
		t.Fatalf("묶음 %d (기대 %d): %+v", len(body.Segments), len(healthCallerPairs), body.Segments)
	}
	zero := fmt.Sprint(make([]int64, 20))
	for index, pair := range healthCallerPairs {
		segment := body.Segments[index]
		if segment.Service != pair.service || segment.Caller != pair.caller || segment.BucketStartMs != (1764201600+int64(index)*30)*1000 {
			t.Errorf("%s: 묶음의 자리가 다르다: %+v", pair.label(), segment)
			continue
		}
		if segment.Class != "health" || segment.Count != 1 || segment.Status["2xx"] != 1 {
			t.Errorf("%s: 갈래 %q · 수 %d · 2xx %d (기대 health · 1 · 1)", pair.label(), segment.Class, segment.Count, segment.Status["2xx"])
		}
		if segment.MaxMs != nil || fmt.Sprint(segment.Buckets) != zero {
			t.Errorf("%s: health 묶음은 분포 0 · max_ms null: %v %v", pair.label(), segment.Buckets, segment.MaxMs)
		}
	}
	if len(body.Requests) != 0 {
		t.Errorf("헬스 줄이 요청별 줄에 실렸다: %+v", body.Requests)
	}
}

// 같은 30초 칸 · 같은 쌍(backend → llm-wrapper)의 보통 요청과 헬스 확인 — request 묶음과 health 묶음이 따로 서고,
// request 묶음은 헬스 줄이 없을 때와 같다.
func TestHealthCallerPairDoesNotChangeRequestNumbers(t *testing.T) {
	defer failOnPanic(t)
	ordinary := []string{}
	for index, duration := range []string{"0.041", "0.120", "1.500"} {
		ordinary = append(ordinary, pairAccess("backend", "llm-wrapper", "POST", "/chat").with(func(line *accessLine) {
			line.requestTime, line.requestID, line.ts = duration, fmt.Sprintf("req-chat-%d", index), fmt.Sprintf("1764201601.%03d", index)
		}).text())
	}
	healthLines := []string{
		pairAccess("backend", "llm-wrapper", "GET", "/health").with(func(line *accessLine) {
			line.requestTime, line.requestID, line.ts = "0.002", "req-llm-health-1", "1764201601.500"
		}).text(),
		pairAccess("backend", "llm-wrapper", "GET", "/health").with(func(line *accessLine) {
			line.status, line.upstreamStatus, line.requestTime, line.requestID, line.ts = "503", "503", "9.000", "req-llm-health-2", "1764201601.600"
		}).text(),
	}

	without, _, _ := cycleWith(t, ordinary...)
	with, _, _ := cycleWith(t, append(append([]string{}, ordinary...), healthLines...)...)

	segmentOf := func(body trafficBody, class string) *trafficSegmentBody {
		for index := range body.Segments {
			segment := body.Segments[index]
			if segment.Service == "llm-wrapper" && segment.Caller == "backend" && segment.Class == class {
				return &body.Segments[index]
			}
		}
		return nil
	}
	before, after := segmentOf(without, "request"), segmentOf(with, "request")
	if before == nil || after == nil {
		t.Fatalf("backend→llm-wrapper request 묶음이 없다: %+v / %+v", without.Segments, with.Segments)
	}
	if !reflect.DeepEqual(*before, *after) {
		t.Errorf("헬스 줄이 request 묶음을 바꿨다:\n전 %+v\n후 %+v", *before, *after)
	}
	if after.Count != 3 || after.Status["2xx"] != 3 || after.Status["5xx"] != 0 || after.MaxMs == nil || *after.MaxMs != 1500 {
		t.Errorf("request 묶음은 보통 요청 셋 · 2xx 3 · 5xx 0 · 가장 긴 응답 1500ms: %+v", *after)
	}
	if len(with.Segments) != 2 {
		t.Errorf("헬스 줄은 따로 health 묶음 하나(묶음 둘): %+v", with.Segments)
	}
	health := segmentOf(with, "health")
	if health == nil {
		t.Fatalf("backend→llm-wrapper health 묶음이 없다: %+v", with.Segments)
	}
	if health.Count != 2 || health.Status["2xx"] != 1 || health.Status["5xx"] != 1 || health.MaxMs != nil || fmt.Sprint(health.Buckets) != fmt.Sprint(make([]int64, 20)) {
		t.Errorf("health 묶음: 수 2 · 2xx 1 · 5xx 1 · 분포 0 · max_ms null: %+v", *health)
	}
	if len(with.Requests) != 3 {
		t.Fatalf("보통 요청 셋의 요청별 줄이 셋이어야 한다: %d줄 %+v", len(with.Requests), with.Requests)
	}
	if !reflect.DeepEqual(without.Requests, with.Requests) {
		t.Errorf("헬스 줄이 요청별 줄을 바꿨다:\n전 %+v\n후 %+v", without.Requests, with.Requests)
	}
	for _, request := range with.Requests {
		if request.Path == "/health" {
			t.Errorf("헬스 줄이 요청별 줄에 실렸다: %+v", request)
		}
	}
}
