package routing

import (
	"fmt"
	"strings"
	"testing"

	"github.com/rlancaster243/context-and-routing-engine/pkg/telemetry"
)

func TestRetestCalibration(t *testing.T) {
	checkRetest(t, false)
}

func TestReservationRetestReplay(t *testing.T) {
	checkRetest(t, true)
}

func checkRetest(t *testing.T, replay bool) {
	t.Helper()
	// Preserve the recorded byte length of each content string and the usage.
	rows := [...]struct {
		tier         telemetry.Tier
		dense        bool
		systemBytes  int
		messageBytes []int
		limit        int64
		usage        replayUsage
	}{
		{telemetry.TierFast, false, 36, []int{18}, 32, replayUsage{28, 0, 3}},
		{telemetry.TierFast, false, 0, []int{17}, 64, replayUsage{12, 0, 8}},
		{telemetry.TierFrontier, false, 36, []int{18}, 128, replayUsage{111, 64, 60}},
		{telemetry.TierBalanced, false, 36, []int{18}, 64, replayUsage{45, 0, 22}},
		{telemetry.TierFast, false, 36, []int{28}, 128, replayUsage{28, 0, 2}},
		{telemetry.TierFast, false, 0, []int{23}, 32, replayUsage{15, 0, 32}},
		{telemetry.TierBalanced, false, 0, []int{17}, 128, replayUsage{34, 0, 30}},
		{telemetry.TierFast, false, 36, []int{19}, 64, replayUsage{26, 0, 2}},
		{telemetry.TierFrontier, false, 0, []int{17}, 192, replayUsage{89, 64, 192}},
		{telemetry.TierFast, false, 36, []int{37}, 128, replayUsage{30, 16, 2}},
		{telemetry.TierFast, false, 36, []int{6793}, 32, replayUsage{1538, 0, 4}},
		{telemetry.TierFrontier, false, 36, []int{28}, 256, replayUsage{111, 64, 57}},
		{telemetry.TierFast, false, 36, []int{4078}, 64, replayUsage{859, 16, 4}},
		{telemetry.TierFast, false, 36, []int{3569}, 128, replayUsage{698, 16, 4}},
		{telemetry.TierBalanced, false, 36, []int{28}, 256, replayUsage{45, 0, 34}},
		{telemetry.TierFrontier, false, 0, []int{23}, 128, replayUsage{92, 64, 128}},
		{telemetry.TierFast, false, 36, []int{4711}, 32, replayUsage{992, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{19}, 192, replayUsage{109, 64, 46}},
		{telemetry.TierFast, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 34}, 64, replayUsage{230, 0, 33}},
		{telemetry.TierFrontier, false, 36, []int{37}, 256, replayUsage{113, 64, 61}},
		{telemetry.TierFast, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 128, replayUsage{524, 16, 4}},
		{telemetry.TierFast, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 32, replayUsage{524, 32, 4}},
		{telemetry.TierFrontier, false, 36, []int{6793}, 128, replayUsage{1532, 64, 50}},
		{telemetry.TierBalanced, false, 0, []int{23}, 64, replayUsage{37, 0, 64}},
		{telemetry.TierFast, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 64, replayUsage{860, 32, 4}},
		{telemetry.TierFrontier, false, 36, []int{4078}, 192, replayUsage{932, 64, 39}},
		{telemetry.TierFast, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 128, replayUsage{860, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{3569}, 256, replayUsage{772, 64, 48}},
		{telemetry.TierFast, false, 36, []int{1, 2, 2, 1, 2, 2, 2, 3, 2, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 1, 3, 1, 2, 3, 2, 3, 25}, 32, replayUsage{206, 0, 2}},
		{telemetry.TierBalanced, false, 36, []int{19}, 128, replayUsage{44, 0, 20}},
		{telemetry.TierFrontier, false, 36, []int{4711}, 128, replayUsage{1061, 64, 62}},
		{telemetry.TierFast, false, 36, []int{3, 2, 1, 2, 3, 2, 2, 2, 3, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 3, 3, 2, 2, 2, 1, 2, 2, 3, 2, 25}, 64, replayUsage{206, 0, 2}},
		{telemetry.TierBalanced, false, 36, []int{37}, 256, replayUsage{47, 0, 27}},
		{telemetry.TierFast, false, 36, []int{2, 3, 1, 2, 2, 2, 2, 1, 2, 2, 2, 3, 3, 2, 2, 1, 2, 2, 2, 2, 2, 2, 1, 2, 3, 2, 2, 1, 2, 3, 25}, 128, replayUsage{206, 0, 2}},
		{telemetry.TierFrontier, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 34}, 192, replayUsage{552, 64, 163}},
		{telemetry.TierFast, false, 36, []int{162}, 32, replayUsage{81, 16, 3}},
		{telemetry.TierFast, false, 36, []int{127}, 64, replayUsage{66, 16, 2}},
		{telemetry.TierFast, false, 36, []int{106}, 128, replayUsage{60, 16, 2}},
		{telemetry.TierFrontier, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 256, replayUsage{1168, 64, 256}},
		{telemetry.TierFast, false, 36, []int{103}, 32, replayUsage{54, 16, 2}},
		{telemetry.TierBalanced, false, 36, []int{6793}, 64, replayUsage{1466, 0, 47}},
		{telemetry.TierFrontier, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 128, replayUsage{1168, 64, 128}},
		{telemetry.TierFast, false, 36, []int{15260}, 64, replayUsage{4563, 0, 3}},
		{telemetry.TierFast, false, 36, []int{15260}, 128, replayUsage{4563, 4560, 3}},
		{telemetry.TierFrontier, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 192, replayUsage{1872, 64, 192}},
		{telemetry.TierBalanced, false, 36, []int{4078}, 128, replayUsage{849, 0, 45}},
		{telemetry.TierFast, false, 36, []int{15260}, 32, replayUsage{4563, 4560, 3}},
		{telemetry.TierFast, false, 45, []int{61}, 64, replayUsage{40, 0, 3}},
		{telemetry.TierFrontier, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 256, replayUsage{1872, 64, 256}},
		{telemetry.TierFast, false, 45, []int{60}, 128, replayUsage{43, 0, 3}},
		{telemetry.TierFast, false, 27, []int{39}, 32, replayUsage{28, 0, 3}},
		{telemetry.TierFast, false, 51, []int{78}, 64, replayUsage{37, 0, 3}},
		{telemetry.TierFrontier, false, 36, []int{1, 2, 2, 1, 2, 2, 2, 3, 2, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 1, 3, 1, 2, 3, 2, 3, 25}, 128, replayUsage{649, 64, 76}},
		{telemetry.TierBalanced, false, 36, []int{3569}, 256, replayUsage{706, 0, 46}},
		{telemetry.TierFast, false, 46, []int{65}, 128, replayUsage{35, 0, 2}},
		{telemetry.TierFrontier, false, 36, []int{3, 2, 1, 2, 3, 2, 2, 2, 3, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 3, 3, 2, 2, 2, 1, 2, 2, 3, 2, 25}, 192, replayUsage{649, 64, 14}},
		{telemetry.TierFast, false, 70, []int{92}, 32, replayUsage{46, 0, 3}},
		{telemetry.TierFrontier, false, 36, []int{2, 3, 1, 2, 2, 2, 2, 1, 2, 2, 2, 3, 3, 2, 2, 1, 2, 2, 2, 2, 2, 2, 1, 2, 3, 2, 2, 1, 2, 3, 25}, 256, replayUsage{649, 64, 47}},
		{telemetry.TierFast, false, 67, []int{136}, 64, replayUsage{82, 0, 2}},
		{telemetry.TierFast, false, 30, []int{59}, 128, replayUsage{39, 0, 3}},
		{telemetry.TierBalanced, false, 36, []int{4711}, 64, replayUsage{1016, 0, 45}},
		{telemetry.TierFast, false, 36, []int{3151}, 32, replayUsage{827, 0, 4}},
		{telemetry.TierFrontier, false, 36, []int{162}, 128, replayUsage{163, 64, 128}},
		{telemetry.TierFast, false, 36, []int{3259}, 64, replayUsage{959, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{127}, 192, replayUsage{149, 64, 77}},
		{telemetry.TierFast, false, 36, []int{4135}, 128, replayUsage{899, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{106}, 256, replayUsage{142, 64, 51}},
		{telemetry.TierFast, false, 36, []int{3619}, 32, replayUsage{815, 16, 4}},
		{telemetry.TierBalanced, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 34}, 128, replayUsage{186, 0, 98}},
		{telemetry.TierFast, false, 36, []int{5899}, 64, replayUsage{2160, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{103}, 128, replayUsage{136, 64, 128}},
		{telemetry.TierFast, false, 36, []int{2611}, 128, replayUsage{779, 16, 4}},
		{telemetry.TierFrontier, false, 36, []int{15260}, 192, replayUsage{4734, 64, 61}},
		{telemetry.TierFast, false, 36, []int{5311}, 32, replayUsage{1032, 16, 4}},
		{telemetry.TierBalanced, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 256, replayUsage{382, 0, 255}},
		{telemetry.TierFast, true, 36, []int{2377}, 64, replayUsage{1286, 16, 3}},
		{telemetry.TierFrontier, false, 36, []int{15260}, 256, replayUsage{4734, 4736, 52}},
		{telemetry.TierFast, true, 36, []int{2382}, 128, replayUsage{1287, 16, 3}},
		{telemetry.TierFrontier, false, 36, []int{15260}, 128, replayUsage{4734, 4736, 40}},
		{telemetry.TierFast, true, 36, []int{2632}, 32, replayUsage{2337, 0, 3}},
		{telemetry.TierFast, true, 36, []int{2632}, 64, replayUsage{2309, 16, 3}},
		{telemetry.TierFrontier, false, 45, []int{61}, 192, replayUsage{126, 64, 77}},
		{telemetry.TierFast, true, 36, []int{3585}, 128, replayUsage{3570, 0, 4}},
		{telemetry.TierBalanced, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 64, replayUsage{382, 0, 64}},
		{telemetry.TierFrontier, false, 45, []int{60}, 256, replayUsage{124, 64, 31}},
		{telemetry.TierFast, true, 36, []int{1675}, 32, replayUsage{975, 0, 4}},
		{telemetry.TierFrontier, false, 27, []int{39}, 128, replayUsage{110, 64, 25}},
		{telemetry.TierFrontier, false, 51, []int{78}, 192, replayUsage{125, 64, 66}},
		{telemetry.TierFrontier, false, 46, []int{65}, 256, replayUsage{130, 64, 69}},
		{telemetry.TierBalanced, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 128, replayUsage{606, 0, 128}},
		{telemetry.TierFrontier, false, 70, []int{92}, 128, replayUsage{130, 64, 93}},
		{telemetry.TierFrontier, false, 67, []int{136}, 192, replayUsage{139, 64, 82}},
		{telemetry.TierFrontier, false, 30, []int{59}, 256, replayUsage{128, 64, 67}},
		{telemetry.TierFrontier, false, 36, []int{3151}, 128, replayUsage{785, 64, 128}},
		{telemetry.TierBalanced, false, 36, []int{15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 15, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 16, 6, 34}, 256, replayUsage{606, 0, 256}},
		{telemetry.TierFrontier, false, 36, []int{3259}, 192, replayUsage{1157, 64, 50}},
		{telemetry.TierBalanced, false, 36, []int{1, 2, 2, 1, 2, 2, 2, 3, 2, 1, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 1, 2, 1, 3, 1, 2, 3, 2, 3, 25}, 64, replayUsage{133, 0, 41}},
		{telemetry.TierFrontier, false, 36, []int{4135}, 256, replayUsage{1109, 64, 178}},
		{telemetry.TierBalanced, false, 36, []int{3, 2, 1, 2, 3, 2, 2, 2, 3, 2, 2, 2, 2, 1, 2, 2, 2, 2, 2, 2, 3, 3, 2, 2, 2, 1, 2, 2, 3, 2, 25}, 128, replayUsage{133, 0, 23}},
		{telemetry.TierFrontier, false, 36, []int{3619}, 128, replayUsage{1073, 64, 123}},
		{telemetry.TierBalanced, false, 36, []int{2, 3, 1, 2, 2, 2, 2, 1, 2, 2, 2, 3, 3, 2, 2, 1, 2, 2, 2, 2, 2, 2, 1, 2, 3, 2, 2, 1, 2, 3, 25}, 256, replayUsage{133, 0, 13}},
		{telemetry.TierFrontier, false, 36, []int{5899}, 192, replayUsage{1446, 64, 192}},
		{telemetry.TierBalanced, false, 36, []int{162}, 64, replayUsage{98, 0, 48}},
		{telemetry.TierFrontier, false, 36, []int{2611}, 256, replayUsage{941, 64, 256}},
		{telemetry.TierBalanced, false, 36, []int{127}, 128, replayUsage{83, 0, 128}},
		{telemetry.TierFrontier, false, 36, []int{5311}, 128, replayUsage{1602, 64, 128}},
		{telemetry.TierBalanced, false, 36, []int{106}, 256, replayUsage{77, 0, 37}},
		{telemetry.TierFrontier, true, 36, []int{2377}, 192, replayUsage{1140, 64, 44}},
		{telemetry.TierFrontier, true, 36, []int{2382}, 256, replayUsage{1140, 64, 44}},
		{telemetry.TierFrontier, true, 36, []int{2632}, 128, replayUsage{1618, 64, 128}},
		{telemetry.TierBalanced, false, 36, []int{103}, 64, replayUsage{70, 0, 63}},
		{telemetry.TierFrontier, true, 36, []int{2632}, 192, replayUsage{1639, 64, 192}},
		{telemetry.TierBalanced, false, 36, []int{15260}, 128, replayUsage{4908, 0, 39}},
		{telemetry.TierFrontier, true, 36, []int{3585}, 256, replayUsage{1907, 64, 256}},
		{telemetry.TierBalanced, false, 36, []int{15260}, 256, replayUsage{4908, 4864, 102}},
		{telemetry.TierFrontier, true, 36, []int{1675}, 128, replayUsage{1013, 64, 128}},
		{telemetry.TierBalanced, false, 36, []int{15260}, 64, replayUsage{4908, 4864, 64}},
		{telemetry.TierBalanced, false, 45, []int{61}, 128, replayUsage{57, 0, 26}},
		{telemetry.TierBalanced, false, 45, []int{60}, 256, replayUsage{58, 0, 16}},
		{telemetry.TierBalanced, false, 27, []int{39}, 64, replayUsage{44, 0, 25}},
		{telemetry.TierBalanced, false, 51, []int{78}, 128, replayUsage{53, 0, 28}},
		{telemetry.TierBalanced, false, 46, []int{65}, 256, replayUsage{54, 0, 22}},
		{telemetry.TierBalanced, false, 70, []int{92}, 64, replayUsage{60, 0, 26}},
		{telemetry.TierBalanced, false, 67, []int{136}, 128, replayUsage{74, 0, 60}},
		{telemetry.TierBalanced, false, 30, []int{59}, 256, replayUsage{59, 0, 22}},
		{telemetry.TierBalanced, false, 36, []int{3151}, 64, replayUsage{779, 0, 64}},
		{telemetry.TierBalanced, false, 36, []int{3259}, 128, replayUsage{935, 0, 128}},
		{telemetry.TierBalanced, false, 36, []int{4135}, 256, replayUsage{779, 0, 256}},
		{telemetry.TierBalanced, false, 36, []int{3619}, 64, replayUsage{851, 0, 64}},
		{telemetry.TierBalanced, false, 36, []int{5899}, 128, replayUsage{1367, 0, 128}},
		{telemetry.TierBalanced, false, 36, []int{2611}, 256, replayUsage{779, 0, 217}},
		{telemetry.TierBalanced, false, 36, []int{5311}, 64, replayUsage{816, 0, 64}},
		{telemetry.TierBalanced, true, 36, []int{2377}, 128, replayUsage{1076, 0, 41}},
		{telemetry.TierBalanced, true, 36, []int{2382}, 256, replayUsage{1076, 0, 38}},
		{telemetry.TierBalanced, true, 36, []int{2632}, 64, replayUsage{1587, 0, 64}},
		{telemetry.TierBalanced, true, 36, []int{2632}, 128, replayUsage{1614, 0, 128}},
		{telemetry.TierBalanced, true, 36, []int{3585}, 256, replayUsage{1843, 0, 256}},
		{telemetry.TierBalanced, true, 36, []int{1675}, 64, replayUsage{944, 0, 64}},
		{telemetry.TierFast, false, 35, []int{85, 157, 46, 50, 35}, 32, replayUsage{130, 0, 32}},
		{telemetry.TierFrontier, false, 35, []int{85, 157, 46, 50, 35}, 128, replayUsage{257, 64, 128}},
		{telemetry.TierFast, false, 35, []int{85, 157, 58, 138, 39, 145, 46, 50, 35}, 64, replayUsage{237, 80, 40}},
		{telemetry.TierBalanced, false, 35, []int{85, 157, 46, 50, 35}, 64, replayUsage{131, 0, 42}},
		{telemetry.TierFast, false, 35, []int{85, 157, 58, 138, 39, 145, 42, 136, 38, 116, 25, 123, 46, 50, 35}, 128, replayUsage{383, 176, 65}},
		{telemetry.TierBalanced, false, 35, []int{85, 157, 58, 138, 39, 145, 46, 50, 35}, 128, replayUsage{226, 0, 43}},
		{telemetry.TierFrontier, false, 35, []int{85, 157, 58, 138, 39, 145, 46, 50, 35}, 192, replayUsage{413, 64, 160}},
		{telemetry.TierBalanced, false, 35, []int{85, 157, 58, 138, 39, 145, 42, 136, 38, 116, 25, 123, 46, 50, 35}, 256, replayUsage{353, 0, 22}},
		{telemetry.TierFrontier, false, 35, []int{85, 157, 58, 138, 39, 145, 42, 136, 38, 116, 25, 123, 46, 50, 35}, 256, replayUsage{628, 64, 145}},
	}
	core, dense := 0, 0
	for i, row := range rows {
		req := Request{
			SystemPrefix:    strings.Repeat("s", row.systemBytes),
			MaxOutputTokens: row.limit,
			Difficulty:      DifficultyLow,
			Risk:            RiskLow,
		}
		if row.tier == telemetry.TierBalanced {
			req.Difficulty = DifficultyMedium
		}
		for _, size := range row.messageBytes {
			req.Messages = append(req.Messages, Message{Role: "user", Content: strings.Repeat("x", size)})
		}
		var strict PromptEstimator
		if row.dense {
			dense++
			strict = StrictOpenAIPromptEstimator
		} else {
			core++
		}
		t.Run(fmt.Sprintf("%s/%03d", row.tier, i+1), func(t *testing.T) {
			if replay {
				replayWithEstimator(t, req, row.tier, row.tier == telemetry.TierFrontier, row.usage, "OK", strict, []int64{row.limit})
				return
			}
			if strict != nil {
				estimate, err := strict(req)
				if err != nil || estimate < row.usage.input {
					t.Fatalf("strict estimate = %d, %v, recorded input = %d", estimate, err, row.usage.input)
				}
				return
			}
			estimate, err := DefaultOpenAIPromptEstimator(req)
			if err != nil || 4*estimate < 5*row.usage.input {
				t.Fatalf("default estimate = %d, %v, recorded input = %d", estimate, err, row.usage.input)
			}
		})
	}
	if core != 129 || dense != 18 {
		t.Fatalf("replayed %d core and %d dense rows", core, dense)
	}
}

func TestEarlierCalibration(t *testing.T) {
	// Each row holds the measured PromptTokens, message count, and input usage.
	rows := [...][3]int64{
		{30, 2, 42},
		{30, 2, 43},
		{37, 2, 47},
		{42, 2, 55},
		{29, 2, 41},
		{39, 2, 45},
		{43, 2, 54},
		{30, 2, 43},
		{41, 2, 57},
		{52, 2, 74},
		{45, 2, 81},
		{55, 2, 91},
		{49, 2, 84},
		{42, 2, 78},
		{46, 2, 71},
		{30, 2, 62},
		{55, 2, 78},
		{48, 2, 149},
		{52, 2, 146},
		{68, 2, 151},
		{47, 2, 136},
		{42, 2, 131},
		{70, 2, 166},
		{30, 2, 123},
		{30, 2, 123},
		{37, 2, 126},
		{37, 2, 130},
		{42, 2, 138},
		{29, 2, 123},
		{39, 2, 128},
		{43, 2, 135},
		{30, 2, 123},
		{41, 2, 138},
		{52, 2, 140},
		{45, 2, 147},
		{55, 2, 157},
		{49, 2, 150},
		{42, 2, 144},
		{46, 2, 137},
		{30, 2, 128},
		{55, 2, 144},
		{48, 2, 149},
		{52, 2, 146},
		{68, 2, 151},
		{47, 2, 136},
		{42, 2, 131},
		{70, 2, 166},

		{961, 20, 1358},
		{965, 20, 1360},
		{961, 20, 1358},
		{965, 20, 1360},
		{961, 20, 1359},
		{965, 20, 1361},
		{961, 20, 1359},
		{965, 20, 1361},
		{961, 20, 1359},
		{965, 20, 1361},
		{961, 20, 1359},
		{965, 20, 1361},
		{961, 20, 1359},
		{965, 20, 1361},
		{961, 20, 1359},
		{965, 20, 1361},
		{1378, 22, 2052},
		{1382, 22, 2054},
		{571, 13, 959},
		{575, 13, 961},
		{1378, 22, 2053},
		{1382, 22, 2055},
		{571, 13, 961},
		{575, 13, 963},
		{1378, 22, 2053},
		{1382, 22, 2055},
		{571, 13, 959},
		{575, 13, 961},
		{1378, 22, 2053},
		{1382, 22, 2055},
		{571, 13, 961},
		{575, 13, 963},
		{918, 25, 919},
		{920, 25, 918},
		{616, 24, 749},
		{618, 24, 748},
		{725, 23, 783},
		{728, 23, 787},
		{447, 20, 601},
		{450, 20, 605},
		{805, 26, 820},
		{807, 26, 823},
		{528, 24, 671},
		{530, 24, 674},
		{672, 24, 693},
		{676, 24, 698},
		{409, 19, 508},
		{413, 19, 513},
		{671, 25, 732},
		{672, 25, 733},
		{414, 20, 521},
		{415, 20, 522},
		{649, 25, 689},
		{653, 25, 692},
		{405, 19, 491},
		{409, 19, 494},
		{580, 24, 640},
		{584, 24, 643},
		{340, 20, 478},
		{344, 20, 481},
		{621, 25, 685},
		{621, 25, 685},
		{398, 20, 503},
		{398, 20, 503},
		{571, 26, 626},
		{573, 26, 627},
		{358, 21, 483},
		{360, 21, 484},
	}
	if len(rows) != 115 {
		t.Fatalf("loaded %d earlier rows", len(rows))
	}
	for i, row := range rows {
		prompt, count, usage := row[0], row[1], row[2]
		req := Request{Messages: make([]Message, count)}
		req.Messages[0] = Message{Role: "user", Content: strings.Repeat("x", int(4*prompt))}
		estimate, err := DefaultOpenAIPromptEstimator(req)
		if err != nil || 4*estimate < 5*usage {
			t.Errorf("row %d: estimated %d with error %v, recorded %d", i+1, estimate, err, usage)
		}
	}
}
