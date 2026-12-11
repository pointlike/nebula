import { lazy } from "solid-js"

export const Insights = lazy(() => import("./Insights"))
export const analysisHref = (id: string) => `#@insights/run?${new URLSearchParams({ id })}`
