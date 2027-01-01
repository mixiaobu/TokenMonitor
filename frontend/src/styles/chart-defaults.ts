// Phase 1.5 spec §3 将 chart-defaults 置于 styles/ 下;实现位于 utils/chart-defaults.ts,
// 本文件为 re-export,两个 import 路径等价(@/utils/chart-defaults 与 @/styles/chart-defaults)。
export {
  baseLineOption,
  baseBarOption,
  lineSeriesDefaults,
  enforceLineConnectNulls,
  readChartColors,
  gibAxisFormatter,
  minuteBoundaryFormatter,
  minuteLabelStep,
  dedupMinuteLabelFormatter,
  bucketIsFuture,
} from '../utils/chart-defaults'
export type { ChartColors } from '../utils/chart-defaults'
