// All durations and Unix timestamps are in microseconds. A missing
// remaining time means there is no defensible point estimate.
export type WorkProgress = { completed: number; total: number; at: number; unit?: string }
export type Estimate = {
  typicalUs?: number; p90Us?: number; p95Us?: number; remainingUs?: number; startUs?: number
  samples: number; confidence?: string; source?: string; slow?: boolean; revisionMatch?: boolean
}
export type Prediction = Estimate & {
  at: number; queueUs?: number; deadline?: number; atRisk?: boolean; reason?: string
  steps?: Record<number, Estimate>
}
