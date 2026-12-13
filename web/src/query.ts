import { createEffect, createMemo, createSignal } from "solid-js"

// Dashboard queries expose inline loading and retry states. Keep the last
// response during refresh, and ignore late answers after navigation or disposal.
export function createQuery<K, T>(source: () => K, load: (key: Exclude<K, false | null | undefined>) => Promise<T>) {
  const key = createMemo(source)
  const [data, setData] = createSignal<T>()
  const [loading, setLoading] = createSignal(true)
  const [error, setError] = createSignal<Error>()
  let generation = 0

  async function run(input: K) {
    const current = ++generation
    setError(undefined)
    if (input == null || input === false) {
      setLoading(false)
      setData(undefined)
      return
    }
    setLoading(true)
    try {
      const result = await load(input as Exclude<K, false | null | undefined>)
      if (current === generation) setData(() => result)
    } catch (e) {
      if (current === generation) setError(e instanceof Error ? e : new Error(String(e)))
    } finally {
      if (current === generation) setLoading(false)
    }
  }

  createEffect(key, input => {
    void run(input)
    return () => { generation++ }
  })
  return {
    refetch: () => run(key()),
    get loading() { return loading() },
    get error() { return error() },
    get data() {
      if (error()) throw error()
      return data()
    },
  }
}
