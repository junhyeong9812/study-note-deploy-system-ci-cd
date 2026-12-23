package agent

// 시각이 거꾸로 간 줄 — 기준: requirement-spec.md(traffic-time-reversal) 2절 불변식 1 ~ 5 · 받아들이는 한계 · 규약 §4.4.
//
// 정한 계약(가짜 도커는 실제 도커처럼 since 이상인 첫 줄 뒤로는 since 로 거르지 않는다 — traffic_fake_docker_test.go):
//   - 한 컨테이너의 응답에서 프레임의 시각이 앞 프레임(또는 읽은 자리)보다 이르면, 그 앞까지 읽은 줄은 그 주기의 항목에 세고
//     그 컨테이너의 읽은 자리를 그 주기의 until(지금 − 2초 · skip 0)로 옮긴다 — 다음 주기는 since=until 로 읽어 같은 줄에서 다시 실패하지 않는다.
//   - 그 주기의 missing 에 <이름>:time_reversal(응답 안의 역전이 몇 번이든 한 번) · 헬스 time_reversals +1 · 헬스의 그 컨테이너 상태 time_reversal.
//   - 역전 뒤의 줄과 그 주기의 until 앞까지 쓰인 줄은 잃는다(드러낸 채). 자리를 앞으로만 옮기므로 같은 줄이 두 항목에 세이지 않는다.
//   - 다른 컨테이너는 영향이 없다.
//   - 받아들이는 한계: 시계가 앞서 있던 동안 쓴 줄(미래 시각)이 로그에 남아 있으면, 그 시각이 until 을 지나기 전에는 도커가 빈 응답을 주고
//     (자리 그대로 · missing 없음), 지난 뒤에는 그 줄을 읽고 뒤의 바로잡힌 줄에서 역전을 만나 위처럼 벗어난다.
//
// 불변식 5(역전이 아닌 읽기 실패는 unreadable · 자리 그대로 · 다음 주기에 같은 자리부터)는 traffic_cases_test.go 의
// TestUnreadableContainersKeepTheirPosition(Id 확인 404 · 500 · logs 404 · 500 · 501 · 기한 · 깨진 머리 · 프레임 가운데 끊김)이 본다.

import (
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

// reversalAt — 시험의 벽시계 처음에서 offset 뒤의 도커 시각(나노초).
func reversalAt(offset time.Duration) int64 { return trafficWallStart.Add(offset).UnixNano() }

// reversalLine — 요청 ID 를 정한 접속 기록 한 줄(줄바꿈 포함). ts 는 lineBaseMillis + order 밀리초.
func reversalLine(requestID string, order int64) string {
	return accessLines(1, lineBaseMillis+order, func(index int, line *accessLine) { line.requestID = requestID })[0] + "\n"
}

// requestIDs — 항목의 요청별 줄의 요청 ID(정렬).
func requestIDs(t *testing.T, item trafficItem) []string {
	t.Helper()
	var identifiers []string
	for _, request := range decodeTrafficBody(t, item).Requests {
		identifiers = append(identifiers, request.RequestID)
	}
	sort.Strings(identifiers)
	return identifiers
}

// containerState — 헬스의 그 컨테이너 상태 글자(아직 없으면 "").
func containerState(t *testing.T, harness *trafficHarness, name string) string {
	t.Helper()
	for _, container := range harness.collector.Health().Containers {
		if container.Name == name {
			if container.State == nil {
				return ""
			}
			return *container.State
		}
	}
	t.Fatalf("헬스에 %s 가 없다", name)
	return ""
}

// cursorPosition — 읽은 자리 파일의 그 컨테이너 자리.
func cursorPosition(t *testing.T, harness *trafficHarness, name string) trafficPosition {
	t.Helper()
	for _, container := range harness.cursorFile().Containers {
		if container.Name == name {
			return container.Position
		}
	}
	t.Fatalf("읽은 자리 파일에 %s 가 없다", name)
	return trafficPosition{}
}

// loggedText — 수집기가 남긴 로그의 글(| 로 이음).
func loggedText(harness *trafficHarness) string {
	var messages []string
	for _, line := range harness.logs.snapshot() {
		messages = append(messages, line.message)
	}
	return strings.Join(messages, "|")
}

// 불변식 1
func TestTimeReversalMovesThePositionToUntilSoTheNextCyclesReadNewLines(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx) // 자리 = 처음(지금부터)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-reversed", 1)) // 앞 줄보다 이르다
	harness.advance(30 * time.Second)
	harness.cycle()
	firstUntil := reversalAt(28 * time.Second)
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(firstUntil), 0}) {
		t.Fatalf("역전을 만난 주기 뒤 읽은 자리 = 그 주기의 until(%s, 0): %+v", dockerTimestamp(firstUntil), position)
	}

	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-second", 2))
	harness.advance(30 * time.Second)
	harness.cycle()
	requests := harness.docker.logRequests()
	if since := requests[len(requests)-1].query["since"]; since != dockerSeconds(firstUntil) {
		t.Fatalf("다음 주기는 옮긴 자리(until)부터 읽는다: since %s, 기대 %s", since, dockerSeconds(firstUntil))
	}
	second := decodeTrafficBody(t, harness.item(2))
	if len(second.Missing) != 0 || second.source(t, nginx).Lines != 1 || strings.Join(requestIDs(t, harness.item(2)), ",") != "req-second" {
		t.Fatalf("다음 주기는 같은 줄에서 다시 실패하지 않고 새 줄을 읽는다: missing %v · %+v · %v", second.Missing, second.Sources, requestIDs(t, harness.item(2)))
	}
	if state := containerState(t, harness, nginx); state != "ok" {
		t.Fatalf("벗어난 뒤의 상태는 ok: %q", state)
	}

	harness.docker.writeRaw(nginx, reversalAt(70*time.Second), reversalLine("req-third", 3))
	harness.advance(30 * time.Second)
	harness.cycle()
	third := decodeTrafficBody(t, harness.item(3))
	if len(third.Missing) != 0 || third.source(t, nginx).Lines != 1 || strings.Join(requestIDs(t, harness.item(3)), ",") != "req-third" {
		t.Fatalf("그다음 주기도 이어 읽는다: missing %v · %+v", third.Missing, third.Sources)
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("역전은 처음 한 번만 센다(다음 주기에 같은 줄을 다시 만나지 않는다): %d", reversals)
	}
}

// 불변식 2
func TestLinesBeforeTheTimeReversalAreCountedInThatCycle(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-before-1", 0))
	harness.docker.writeRaw(nginx, reversalAt(6*time.Second), reversalLine("req-before-2", 1))
	harness.docker.writeRaw(nginx, reversalAt(4*time.Second), reversalLine("req-reversed", 2))
	harness.docker.writeRaw(nginx, reversalAt(7*time.Second), reversalLine("req-after", 3))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(1))
	source := body.source(t, nginx)
	if source.Lines != 2 || source.Unparsed != 0 || source.Ignored != 0 || strings.Join(requestIDs(t, harness.item(1)), ",") != "req-before-1,req-before-2" {
		t.Fatalf("역전을 만나기 전에 읽은 줄은 그 주기의 항목에 센다: %+v · %v", source, requestIDs(t, harness.item(1)))
	}
	requireObserveAccepts(t, harness.item(1))
}

// 불변식 3 — traffic_cases_test.go 의 TestFrameTimestampGoingBackwardsIsReportedAsTimeReversal 이 missing · 헬스의 수를 보고, 여기서는 상태 글자까지.
func TestTimeReversalIsReportedInMissingHealthAndContainerState(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(6*time.Second), reversalLine("req-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-reversed", 1))
	harness.advance(30 * time.Second)
	harness.cycle()
	item := harness.item(1)
	body := decodeTrafficBody(t, item)
	if strings.Join(body.Missing, ",") != nginx+":time_reversal" {
		t.Fatalf("missing 에 <컨테이너>:time_reversal(unreadable 아님): %v", body.Missing)
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("헬스 time_reversals 가 하나 는다: %d", reversals)
	}
	if state := containerState(t, harness, nginx); state != "time_reversal" {
		t.Fatalf("컨테이너 상태 글자는 time_reversal: %q", state)
	}
	requireObserveAccepts(t, item) // 관측 서버의 missing 꼴(TrafficEntry.kt:174)을 지난다
}

// 불변식 4
func TestLinesAcrossTheTimeReversalAreCountedOnceOverTwoCycles(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-a", 0))
	harness.docker.writeRaw(nginx, reversalAt(6*time.Second), reversalLine("req-b", 1))
	harness.docker.writeRaw(nginx, reversalAt(4*time.Second), reversalLine("req-lost-reversed", 2))
	harness.docker.writeRaw(nginx, reversalAt(10*time.Second), reversalLine("req-lost-after", 3))
	harness.advance(30 * time.Second)
	harness.cycle()
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-c", 4))
	harness.docker.writeRaw(nginx, reversalAt(41*time.Second), reversalLine("req-d", 5))
	harness.advance(30 * time.Second)
	harness.cycle()
	seen := map[string]int{}
	for _, item := range harness.stream.items() {
		for _, identifier := range requestIDs(t, item) {
			seen[identifier]++
		}
	}
	want := map[string]int{"req-a": 1, "req-b": 1, "req-c": 1, "req-d": 1}
	if len(seen) != len(want) {
		t.Fatalf("두 주기의 항목을 합쳐 줄마다 한 번(역전 뒤 그 주기의 줄은 잃는다): %v, 기대 %v", seen, want)
	}
	for identifier, count := range want {
		if seen[identifier] != count {
			t.Fatalf("두 주기의 항목을 합쳐 줄마다 한 번: %v, 기대 %v", seen, want)
		}
	}
	if lines := totalLines(t, harness.stream.items()); lines != 4 {
		t.Fatalf("두 주기의 lines 합 = 4: %d", lines)
	}
}

func TestTwoTimeReversalsInOneResponseAreReportedOnce(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-reversed-1", 1))
	harness.docker.writeRaw(nginx, reversalAt(4*time.Second), reversalLine("req-between", 2))
	harness.docker.writeRaw(nginx, reversalAt(2*time.Second), reversalLine("req-reversed-2", 3))
	harness.docker.writeRaw(nginx, reversalAt(8*time.Second), reversalLine("req-after", 4))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(1))
	if strings.Join(body.Missing, ",") != nginx+":time_reversal" || body.source(t, nginx).Lines != 1 ||
		strings.Join(requestIDs(t, harness.item(1)), ",") != "req-before" {
		t.Fatalf("한 응답에 역전이 두 번이어도 missing 에 한 번 · 첫 역전 앞의 줄만: %v · %+v · %v", body.Missing, body.Sources, requestIDs(t, harness.item(1)))
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("한 주기의 한 컨테이너는 time_reversals 를 하나만 올린다: %d", reversals)
	}
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(28 * time.Second)), 0}) {
		t.Fatalf("자리 = 그 주기의 until: %+v", position)
	}
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-next", 5))
	harness.advance(30 * time.Second)
	harness.cycle()
	if next := decodeTrafficBody(t, harness.item(2)); len(next.Missing) != 0 || strings.Join(requestIDs(t, harness.item(2)), ",") != "req-next" {
		t.Fatalf("다음 주기는 새 줄을 읽는다: %v · %v", next.Missing, requestIDs(t, harness.item(2)))
	}
}

func TestTimeReversalInOneContainerDoesNotAffectTheOther(t *testing.T) {
	defer failOnPanic(t)
	const front = "front-nginx"
	harness := startedHarness(t, nginx, front)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-nginx-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-nginx-reversed", 1))
	harness.docker.writeRaw(front, reversalAt(5*time.Second), reversalLine("req-front-1", 2))
	harness.docker.writeRaw(front, reversalAt(7*time.Second), reversalLine("req-front-2", 3))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(1))
	if strings.Join(body.Missing, ",") != nginx+":time_reversal" {
		t.Fatalf("역전은 그 컨테이너만: %v", body.Missing)
	}
	frontSource := body.source(t, front)
	if frontSource.Lines != 2 || frontSource.To != (trafficPosition{dockerTimestamp(reversalAt(7 * time.Second)), 1}) {
		t.Fatalf("다른 컨테이너는 평소처럼 읽고 자리는 마지막 줄: %+v", frontSource)
	}
	if position := cursorPosition(t, harness, front); position != (trafficPosition{dockerTimestamp(reversalAt(7 * time.Second)), 1}) {
		t.Fatalf("다른 컨테이너의 읽은 자리는 그 마지막 줄(until 로 옮기지 않는다): %+v", position)
	}
	if state := containerState(t, harness, front); state != "ok" {
		t.Fatalf("다른 컨테이너의 상태는 ok: %q", state)
	}
	if state := containerState(t, harness, nginx); state != "time_reversal" {
		t.Fatalf("역전을 만난 컨테이너의 상태는 time_reversal: %q", state)
	}
	harness.docker.writeRaw(front, reversalAt(40*time.Second), reversalLine("req-front-3", 4))
	harness.docker.writeRaw(nginx, reversalAt(41*time.Second), reversalLine("req-nginx-next", 5))
	harness.advance(30 * time.Second)
	harness.cycle()
	next := decodeTrafficBody(t, harness.item(2))
	if len(next.Missing) != 0 || next.source(t, front).Lines != 1 || next.source(t, nginx).Lines != 1 {
		t.Fatalf("다음 주기에는 둘 다 새 줄을 읽는다: %v · %+v", next.Missing, next.Sources)
	}
}

// 받아들이는 한계 — 실제 서버의 꼴: 부팅 직후 9시간 앞선 시각으로 쓴 줄 뒤에 바로잡힌 시각의 줄이 온다.
func TestFutureLinesLeftByAClockAheadGiveEmptyResponsesUntilTheirTimePasses(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx) // 자리 = 처음
	const ahead = 9 * time.Hour
	harness.docker.writeRaw(nginx, reversalAt(ahead+40*time.Second), reversalLine("req-future", 0)) // 시계가 앞서 있던 동안
	harness.docker.writeRaw(nginx, reversalAt(20*time.Second), reversalLine("req-corrected-1", 1))  // 바로잡힌 뒤
	harness.docker.writeRaw(nginx, reversalAt(50*time.Second), reversalLine("req-corrected-2", 2))
	startPosition := cursorPosition(t, harness, nginx)
	for cycle := 1; cycle <= 2; cycle++ {
		calls := len(harness.docker.logRequests())
		harness.advance(30 * time.Second)
		harness.cycle()
		body := decodeTrafficBody(t, harness.item(cycle))
		if len(harness.docker.logRequests()) != calls+1 || len(body.Missing) != 0 || totalLines(t, []trafficItem{harness.item(cycle)}) != 0 {
			t.Fatalf("미래 시각의 줄이 until 을 지나기 전에는 도커가 빈 응답(읽기는 한다 · missing 없음): 주기 %d · %v · %+v", cycle, body.Missing, body.Sources)
		}
		if position := cursorPosition(t, harness, nginx); position != startPosition {
			t.Fatalf("빈 응답이면 자리 그대로: %+v → %+v", startPosition, position)
		}
	}

	harness.advance(ahead) // 벽시계가 미래 시각의 줄을 지난다(지금 = 9시간 + 60초 · until = 9시간 + 58초)
	harness.cycle()
	passed := decodeTrafficBody(t, harness.item(3))
	if strings.Join(passed.Missing, ",") != nginx+":time_reversal" || strings.Join(requestIDs(t, harness.item(3)), ",") != "req-future" {
		t.Fatalf("지난 뒤에는 미래 시각의 줄을 읽고, 바로잡힌 줄에서 역전을 만나 드러낸다: %v · %v", passed.Missing, requestIDs(t, harness.item(3)))
	}
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(ahead + 58*time.Second)), 0}) {
		t.Fatalf("자리 = 그 주기의 until: %+v", position)
	}
	harness.docker.writeRaw(nginx, reversalAt(ahead+70*time.Second), reversalLine("req-after", 3))
	harness.advance(30 * time.Second)
	harness.cycle()
	if after := decodeTrafficBody(t, harness.item(4)); len(after.Missing) != 0 || strings.Join(requestIDs(t, harness.item(4)), ",") != "req-after" {
		t.Fatalf("그 뒤로는 스스로 풀려 새 줄을 읽는다: %v · %v", after.Missing, requestIDs(t, harness.item(4)))
	}
}

// 불변식 2 · 4 — 역전 앞의 줄이 묶음 상한(60개)을 넘어 항목이 끊겨도 버리지 않는다(끊긴 자리부터 잇고, 다 실은 뒤에 until 로 옮긴다).
func TestLinesBeforeTheTimeReversalSurviveTheSegmentLimit(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	writeLines(harness, nginx, 5*time.Second, distinctCellLines(70, 0))
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-reversed", 0))
	harness.advance(30 * time.Second)
	var written []trafficCursorFile // 이 주기에 파일에 적은 것의 차례(항목마다 written · sent)
	harness.setCursorWriteFault(func(content []byte) error {
		var file trafficCursorFile
		if err := json.Unmarshal(content, &file); err != nil {
			return err
		}
		written = append(written, file)
		return nil
	})
	harness.cycle()
	if items := len(harness.stream.items()); items != 3 || len(written) != 4 {
		t.Fatalf("한 주기에 끊긴 항목과 이어지는 항목 둘: 항목 %d개(처음 하나 포함) · 파일 쓰기 %d번", items, len(written))
	}
	cut, rest := decodeTrafficBody(t, harness.item(1)), decodeTrafficBody(t, harness.item(2))
	if len(cut.Missing) != 0 || strings.Join(rest.Missing, ",") != nginx+":time_reversal" {
		t.Fatalf("끊긴 항목에는 역전을 싣지 않고 이어지는 항목에 한 번 싣는다: %v · %v", cut.Missing, rest.Missing)
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("한 역전은 수 하나(끊긴 항목에서는 세지 않는다): %d", reversals)
	}
	if position := written[1].Containers[0]; !position.Anchored || position.Position != cut.source(t, nginx).To || position.Position == (trafficPosition{dockerTimestamp(reversalAt(28 * time.Second)), 0}) {
		t.Fatalf("끊긴 항목 뒤의 자리 = 끊긴 자리(until 아님) · anchored: %+v", position)
	}
	seen := map[string]int{}
	var missing []string
	for _, item := range harness.stream.items()[1:] {
		requireObserveAccepts(t, item)
		missing = append(missing, decodeTrafficBody(t, item).Missing...)
		for _, identifier := range requestIDs(t, item) {
			seen[identifier]++
		}
	}
	if lines := totalLines(t, harness.stream.items()); lines != 70 || len(seen) != 70 || seen["req-reversed"] != 0 {
		t.Fatalf("역전 앞의 70줄을 한 번씩 싣는다: lines %d · 요청 ID %d가지", lines, len(seen))
	}
	if !strings.Contains(strings.Join(missing, ","), nginx+":time_reversal") {
		t.Fatalf("역전은 missing 에 드러난다: %v", missing)
	}
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(28 * time.Second)), 0}) {
		t.Fatalf("주기가 끝나면 자리 = until: %+v", position)
	}
}

// 불변식 3 · 5 — 다시 만들어진 컨테이너의 처음부터 읽기에서 역전을 만나면 교체와 역전을 모두 드러낸다(하나가 다른 하나를 가리지 않는다).
func TestTimeReversalInAReplacedContainerReportsBoth(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.advance(30 * time.Second)
	harness.cycle() // 옛 컨테이너의 Id 를 읽은 자리에 적는다
	harness.docker.recreate(nginx, 1)
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(35*time.Second), reversalLine("req-reversed", 1))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(2))
	if strings.Join(body.Missing, ",") != nginx+":replaced,"+nginx+":time_reversal" || body.source(t, nginx).Lines != 1 {
		t.Fatalf("replaced 와 time_reversal 을 모두 싣는다: %v · %+v", body.Missing, body.Sources)
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("헬스 time_reversals 가 하나 는다: %d", reversals)
	}
	container := harness.cursorFile().Containers[0]
	if container.ID != trafficContainerID(nginx, 1) || container.Position != (trafficPosition{dockerTimestamp(reversalAt(58 * time.Second)), 0}) {
		t.Fatalf("새 Id 로 바꾸고 자리 = until: %+v", container)
	}
}

// 불변식 3 · 5 — 읽은 자리의 줄이 돌려져 사라졌고 남은 줄에서 역전을 만나면 돌림과 역전을 모두 드러낸다.
func TestTimeReversalInARotatedLogReportsBoth(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-old", 0))
	harness.advance(30 * time.Second)
	harness.cycle() // 자리 = 5초의 줄(anchored)
	harness.docker.rotate(nginx, trafficWallStart.Add(20*time.Second))
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-before", 1))
	harness.docker.writeRaw(nginx, reversalAt(35*time.Second), reversalLine("req-reversed", 2))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(2))
	if strings.Join(body.Missing, ",") != nginx+":rotated,"+nginx+":time_reversal" || strings.Join(requestIDs(t, harness.item(2)), ",") != "req-before" {
		t.Fatalf("rotated 와 time_reversal 을 모두 싣는다: %v · %v", body.Missing, requestIDs(t, harness.item(2)))
	}
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("헬스 time_reversals 가 하나 는다: %d", reversals)
	}
	container := harness.cursorFile().Containers[0]
	if container.Anchored || container.Position != (trafficPosition{dockerTimestamp(reversalAt(58 * time.Second)), 0}) {
		t.Fatalf("자리 = until · anchored 아님: %+v", container)
	}
	harness.advance(30 * time.Second)
	harness.cycle()
	if next := decodeTrafficBody(t, harness.item(3)); len(next.Missing) != 0 {
		t.Fatalf("다음 주기가 빈 응답이어도 헛 rotated 를 내지 않는다: %v", next.Missing)
	}
}

// 불변식 3 — 읽은 자리 파일에 적지 못한 주기는 같은 역전을 다시 만난다. 적은 항목에 실린 역전만 한 번 센다.
func TestTimeReversalIsCountedOnlyAfterTheCursorIsWritten(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(5*time.Second), reversalLine("req-before", 0))
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-reversed", 1))
	harness.setCursorWriteFault(func([]byte) error { return errors.New("디스크가 찼다") })
	for range 3 {
		harness.advance(30 * time.Second)
		harness.cycle()
	}
	if state := containerState(t, harness, nginx); state == "time_reversal" || strings.Contains(loggedText(harness), "time reversal") {
		t.Fatalf("적지 못한 주기에는 상태도 로그도 역전으로 확정하지 않는다: %q · %v", state, loggedText(harness))
	}
	if health := harness.collector.Health(); health.TimeReversals != 0 || health.CursorWriteFailures != 3 {
		t.Fatalf("적지 못한 주기의 역전은 세지 않는다: time_reversals %d · cursor_write_failures %d", health.TimeReversals, health.CursorWriteFailures)
	}
	harness.setCursorWriteFault(nil)
	harness.advance(30 * time.Second)
	harness.cycle()
	if reversals := harness.collector.Health().TimeReversals; reversals != 1 {
		t.Fatalf("쓰기가 돌아오면 그 역전을 한 번 센다: %d", reversals)
	}
	if state := containerState(t, harness, nginx); state != "time_reversal" {
		t.Fatalf("적은 뒤의 상태는 time_reversal: %q", state)
	}
	if logged := strings.Count(loggedText(harness), "traffic container "+nginx+" time reversal — lines may be lost"); logged != 1 {
		t.Fatalf("적은 뒤 경고 로그 한 줄(컨테이너 이름만): %v", loggedText(harness))
	}
	if lines := totalLines(t, harness.stream.items()); lines != 1 || strings.Join(decodeTrafficBody(t, harness.item(1)).Missing, ",") != nginx+":time_reversal" {
		t.Fatalf("역전 앞의 줄은 한 번 · 역전은 그 항목에 드러난다: lines %d · %v", lines, decodeTrafficBody(t, harness.item(1)).Missing)
	}
}

// 불변식 1 · 4 — 도커의 since 는 같은 시각을 포함한다: 역전 앞의 줄이 until 과 같은 시각이어도 그 줄과 그 역전을 다음 주기에 다시 세지 않는다.
func TestLineExactlyAtUntilBeforeTheTimeReversalIsCountedOnce(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(28*time.Second), reversalLine("req-at-until", 0)) // 첫 주기의 until 과 같다
	harness.docker.writeRaw(nginx, reversalAt(3*time.Second), reversalLine("req-reversed", 1))
	harness.advance(30 * time.Second)
	harness.cycle()
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(28*time.Second) + 1), 0}) {
		t.Fatalf("센 줄의 시각이 until 이면 자리 = until + 1ns: %+v", position)
	}
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-new", 2))
	harness.advance(30 * time.Second)
	harness.cycle()
	if second := decodeTrafficBody(t, harness.item(2)); len(second.Missing) != 0 || strings.Join(requestIDs(t, harness.item(2)), ",") != "req-new" {
		t.Fatalf("다음 주기는 새 줄만 읽는다: %v · %v", second.Missing, requestIDs(t, harness.item(2)))
	}
	if lines, reversals := totalLines(t, harness.stream.items()), harness.collector.Health().TimeReversals; lines != 2 || reversals != 1 {
		t.Fatalf("줄마다 한 번 · 역전도 한 번: lines %d · time_reversals %d", lines, reversals)
	}
}

// 읽은 자리의 줄 바로 뒤가 역전(응답 = 자리의 줄 · 거꾸로 간 줄) — 새로 세는 줄이 없어도 벗어난다.
func TestTimeReversalRightAfterTheAnchoredPositionStillMoves(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(20*time.Second), reversalLine("req-position", 0))
	harness.advance(30 * time.Second)
	harness.cycle() // 자리 = (20초, 1) · anchored
	harness.docker.writeRaw(nginx, reversalAt(15*time.Second), reversalLine("req-reversed", 1))
	harness.advance(30 * time.Second)
	harness.cycle()
	body := decodeTrafficBody(t, harness.item(2))
	if strings.Join(body.Missing, ",") != nginx+":time_reversal" || body.source(t, nginx).Lines != 0 {
		t.Fatalf("새로 세는 줄 없이 역전만 드러낸다(rotated 아님): %v · %+v", body.Missing, body.Sources)
	}
	if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(58 * time.Second)), 0}) {
		t.Fatalf("자리 = 그 주기의 until: %+v", position)
	}
	harness.docker.writeRaw(nginx, reversalAt(70*time.Second), reversalLine("req-next", 2))
	harness.advance(30 * time.Second)
	harness.cycle()
	if next := decodeTrafficBody(t, harness.item(3)); len(next.Missing) != 0 || strings.Join(requestIDs(t, harness.item(3)), ",") != "req-next" {
		t.Fatalf("다음 주기는 새 줄을 읽는다: %v · %v", next.Missing, requestIDs(t, harness.item(3)))
	}
}

// 실제 서버의 차례 — 시계가 9시간 앞선 동안 읽은 자리를 잡고, 바로잡힌 뒤에는 clock_behind 로 건너뛰다가, 그 시각이 지나면 역전을 만나 벗어난다.
func TestClockBehindThenTimeReversalAfterTheNineHoursPass(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	const ahead = 9 * time.Hour
	harness.clock.shiftWall(ahead)
	harness.docker.writeRaw(nginx, reversalAt(ahead+5*time.Second), reversalLine("req-ahead", 0))
	harness.advance(30 * time.Second)
	harness.cycle() // 자리 = 9시간 5초 · anchored
	harness.clock.shiftWall(-ahead)
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-corrected", 1))
	for cycle := 2; cycle <= 3; cycle++ {
		harness.advance(30 * time.Second)
		harness.cycle()
		if missing := decodeTrafficBody(t, harness.item(cycle)).Missing; strings.Join(missing, ",") != nginx+":clock_behind" {
			t.Fatalf("자리가 지금 − 2초보다 뒤인 동안은 읽지 않는다: 주기 %d · %v", cycle, missing)
		}
	}
	harness.advance(ahead)
	harness.cycle()
	passed := decodeTrafficBody(t, harness.item(4))
	if strings.Join(passed.Missing, ",") != nginx+":time_reversal" || passed.source(t, nginx).Lines != 0 {
		t.Fatalf("시각이 지난 뒤 바로잡힌 줄에서 역전을 만난다: %v · %+v", passed.Missing, passed.Sources)
	}
	harness.docker.writeRaw(nginx, reversalAt(ahead+100*time.Second), reversalLine("req-after", 2))
	harness.advance(30 * time.Second)
	harness.cycle()
	if after := decodeTrafficBody(t, harness.item(5)); len(after.Missing) != 0 || strings.Join(requestIDs(t, harness.item(5)), ",") != "req-after" {
		t.Fatalf("그 뒤로는 새 줄을 읽는다: %v · %v", after.Missing, requestIDs(t, harness.item(5)))
	}
	if health := harness.collector.Health(); health.ClockBehind != 2 || health.TimeReversals != 1 {
		t.Fatalf("clock_behind 2 · time_reversals 1: %d · %d", health.ClockBehind, health.TimeReversals)
	}
}

// 표준 오류의 줄이 since 를 풀어 읽은 자리보다 이른 줄부터 다시 와도, 자리의 줄을 만나기 전의 줄은 이미 읽은 줄이다 — 역전도 돌림도 아니다.
func TestReplayedLinesBeforeTheAnchoredPositionAreNotATimeReversal(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeRaw(nginx, reversalAt(10*time.Second), reversalLine("req-y", 0))
	harness.docker.writeStderr(nginx, reversalAt(11500*time.Millisecond), "stderr\n") // 이 뒤 시계가 1초 뒤로
	harness.docker.writeRaw(nginx, reversalAt(11*time.Second), reversalLine("req-c1", 1))
	harness.docker.writeRaw(nginx, reversalAt(11300*time.Millisecond), reversalLine("req-c2", 2))
	harness.advance(30 * time.Second)
	harness.cycle() // 자리 = (11.3초, 1) · anchored
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-next", 3))
	harness.advance(30 * time.Second)
	harness.cycle() // 응답 = c1 · c2 · next
	second := decodeTrafficBody(t, harness.item(2))
	if len(second.Missing) != 0 || strings.Join(requestIDs(t, harness.item(2)), ",") != "req-next" {
		t.Fatalf("이미 읽은 줄은 건너뛰고 새 줄만: %v · %v", second.Missing, requestIDs(t, harness.item(2)))
	}
	if lines, reversals := totalLines(t, harness.stream.items()), harness.collector.Health().TimeReversals; lines != 4 || reversals != 0 {
		t.Fatalf("줄마다 한 번 · 역전 없음: lines %d · time_reversals %d", lines, reversals)
	}
}

// 다시 온 줄이 프레임 상한(5,000)보다 많아도 같은 자리에서 맴돌지 않는다.
func TestReplayedLinesBeyondTheFrameLimitDoNotStallThePosition(t *testing.T) {
	defer failOnPanic(t)
	harness := startedHarness(t, nginx)
	harness.docker.writeStderr(nginx, reversalAt(20*time.Second), "stderr\n")
	harness.docker.write(nginx, trafficWallStart.Add(10*time.Second), accessLines(6000, lineBaseMillis, nil)...) // 10초 ~ 10.006초
	harness.advance(30 * time.Second)
	harness.cycle() // 5,000 + 1,000
	harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-next", 0))
	harness.advance(30 * time.Second)
	harness.cycle() // 6,000번째 줄 앞의 5,999줄이 다시 온다
	for _, item := range harness.stream.items()[1:] {
		if missing := decodeTrafficBody(t, item).Missing; len(missing) != 0 {
			t.Fatalf("다시 온 줄은 역전도 돌림도 아니다: %v", missing)
		}
	}
	if lines := totalLines(t, harness.stream.items()); lines != 6001 {
		t.Fatalf("줄마다 한 번: %d", lines)
	}
}

// 자리의 줄이 돌려져 사라졌으면 이른 줄은 이미 읽은 줄이 아니다 — 돌림과 역전을 모두 드러내고 until 로 옮긴다.
func TestReplayWithoutThePositionLineIsRotation(t *testing.T) {
	for name, later := range map[string]bool{"이른 줄만 남음": false, "뒤에 더 늦은 줄이 있음": true} {
		t.Run(name, func(t *testing.T) {
			defer failOnPanic(t)
			harness := startedHarness(t, nginx)
			harness.docker.writeRaw(nginx, reversalAt(20*time.Second), reversalLine("req-position", 0))
			harness.advance(30 * time.Second)
			harness.cycle()
			harness.docker.set(nginx, func(container *fakeLogContainer) { container.lines = nil })
			harness.docker.writeStderr(nginx, reversalAt(25*time.Second), "stderr\n")
			harness.docker.writeRaw(nginx, reversalAt(18*time.Second), reversalLine("req-early", 1))
			if later {
				harness.docker.writeRaw(nginx, reversalAt(40*time.Second), reversalLine("req-later", 2))
			}
			harness.advance(30 * time.Second)
			harness.cycle()
			body := decodeTrafficBody(t, harness.item(2))
			if strings.Join(body.Missing, ",") != nginx+":rotated,"+nginx+":time_reversal" || body.source(t, nginx).Lines != 0 {
				t.Fatalf("돌림과 역전을 모두 드러낸다: %v · %+v", body.Missing, body.Sources)
			}
			if position := cursorPosition(t, harness, nginx); position != (trafficPosition{dockerTimestamp(reversalAt(58 * time.Second)), 0}) {
				t.Fatalf("자리 = 그 주기의 until: %+v", position)
			}
		})
	}
}
