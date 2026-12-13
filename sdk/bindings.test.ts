import assert from "node:assert/strict"
import { test } from "node:test"
import { all, child, environment, extension, pipeline, resource, secret, step, type Resource, type Secret } from "@nebula/sdk"
import { exec, workspace, type Artifact } from "@nebula/sdk/build"
import { assertCalls, mock, simulate, type BindingRequest } from "@nebula/sdk/testing"

const npm: Secret = secret("npm-config")
const registry: Resource<"oci.registry/v1"> = resource("releases", "oci.registry/v1")
const tree: Artifact = { kind: "tree", digest: "fixture", size: 2 }

test("references are opaque and fail at JSON boundaries before reaching a mock", async () => {
  const send = step<unknown>("ci.send")
  const forward = pipeline("forward", (value: unknown) => send(value))
  for (const ref of [npm, registry]) {
    assert.ok(Object.isFrozen(ref))
    assert.deepEqual(Object.keys(ref), [])
    assert.throws(() => String(ref), /secretFiles or resourceFiles/)
    assert.throws(() => JSON.stringify({ nested: [ref] }), /cannot be serialized/)
    for (const task of [send({ ref }), child(forward, ref), pipeline("leak", () => ({ ref }))()]) {
      const result = await simulate<unknown>(task, { overrides: [mock(send, undefined)] })
      assert.equal(result.status, "failed")
      assert.match(String(result.error), /cannot be serialized/)
      assertCalls(result, send, 0)
      assert.equal(result.calls(forward).length, 0)
    }
  }
})

test("container exec captures sorted logical requests outside the command and cache options", async () => {
  const builder = environment("builder", { image: "node:24" })
  const command = { argv: ["npm", "publish"], env: { MODE: "test" }, outputs: ["out"], cache: { version: "v1" } } as const
  const secretFiles = { NPM_CONFIG_USERCONFIG: npm, CONFIG: npm }
  const env = { ...command.env }
  const publish = exec("publish", {
    ...command, env, environment: builder, secretFiles, resourceFiles: { DESTINATION: registry },
  })
  secretFiles.CONFIG = secret("other")
  Object.assign(env, { CONFIG: "changed" })
  const expected: readonly BindingRequest[] = [
    { env: "CONFIG", name: "npm-config" },
    { env: "DESTINATION", name: "releases", type: "oci.registry/v1" },
    { env: "NPM_CONFIG_USERCONFIG", name: "npm-config" },
  ]
  const result = await simulate(publish, {
    bindings: [secret("npm-config"), resource("releases", "oci.registry/v1")],
    overrides: [mock(exec, (input, info) => {
      assert.deepEqual(input, command)
      assert.deepEqual(info.requestedEnvironment, builder)
      assert.deepEqual(info.bindings, expected)
      assert.ok(Object.isFrozen(info.bindings) && info.bindings!.every(Object.isFrozen))
      return tree
    })],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output.digest, tree.digest)
  assertCalls(result, exec, [[command]])
  assert.deepEqual(result.calls(exec)[0].bindings, expected)
  assert.deepEqual(result.trace[0].scheduling?.bindings, expected)

  const plain = await simulate(exec("host", { argv: ["true"], secretFiles: {} }), { overrides: [mock(exec, undefined)] })
  assert.equal(plain.status, "passed")
  assert.equal(plain.trace[0].scheduling, undefined)
  assert.ok(!("bindings" in plain.calls(exec)[0]))
  assertCalls(plain, exec, [[{ argv: ["true"] }]])
})

test("typed extension and positional step mocks see the same requests across retries", async () => {
  const tag = step<(app: string, version: number) => string>("ci.tag", { resourceFiles: { REGISTRY: registry } })
  const publish = extension("ci.publish", {
    input: raw => String(raw).trim(), output: Number,
    secretFiles: { CONFIG: npm }, retry: { attempts: 2 },
    concurrency: { group: label => label.toUpperCase(), limit: 1 },
  })
  const result = await simulate(publish(tag("app", 2)), {
    overrides: [
      mock(tag, (app, version, { bindings }) => {
        assert.deepEqual(bindings, [{ env: "REGISTRY", name: "releases", type: "oci.registry/v1" }])
        return ` ${app}:${version} `
      }),
      mock(publish, (label, { attempt, bindings }) => {
        assert.deepEqual(bindings, [{ env: "CONFIG", name: "npm-config" }])
        if (attempt === 1) throw Error("busy")
        return label.length
      }),
    ],
  })
  assert.equal(result.status, "passed")
  assert.equal(result.output, 5)
  assertCalls(result, tag, [["app", 2]])
  assertCalls(result, publish, [["app:2"], ["app:2"]])
  const [first, second] = result.calls(publish)
  assert.deepEqual(first.bindings, second.bindings)
  assert.equal(result.trace[first.id - 1].scheduling?.concurrency?.group, "APP:2")
})

test("an explicit simulation table checks names and types before dispatching the turn", async () => {
  const check = step("check")
  const task = all([check(), exec("publish", {
    argv: ["publish"], secretFiles: { CONFIG: npm }, resourceFiles: { REGISTRY: registry },
  })])
  const overrides = [mock(check, undefined), mock(exec, undefined)]
  for (const bindings of [[], [registry], [npm, secret("releases")], [npm, resource("releases", "oci.registry/v2")]]) {
    const result = await simulate(task, { bindings, overrides })
    assert.equal(result.status, "failed")
    assert.match(String(result.error), /Missing .* binding "(npm-config|releases)" for step "publish"/)
    assertCalls(result, check, 0)
    assertCalls(result, exec, 0)
  }
  await assert.rejects(simulate(task, { bindings: [npm, secret("npm-config")] }), /Duplicate binding/)
  // @ts-expect-error simulations accept references only, never credential values
  await assert.rejects(simulate(task, { bindings: ["npm-config"] }), /secret\(\) or resource\(\)/)
  assert.equal((await simulate(task, { bindings: [npm, registry], overrides })).status, "passed")
})

test("reject malformed or conflicting requests and unsupported targets at declaration", async () => {
  for (const name of ["", "../token", "abc\n", "a".repeat(65)]) {
    assert.throws(() => secret(name), /name/)
    assert.throws(() => resource(name, "oci.registry/v1"), /name/)
  }
  for (const type of ["", "oci.registry", "oci/v0", "oci/v01", "oci/v1234567", "a/b/v1"]) {
    assert.throws(() => resource("registry", type), /resource type/)
  }
  for (const key of ["", "1A", "A-B", "A=B", "A".repeat(129)]) {
    assert.throws(() => exec("x", { argv: ["x"], secretFiles: { [key]: npm } }), /environment name/)
  }
  for (const key of ["Path", "HOME", "tmpdir", "TRACEPARENT", "NEBULA_IDEMPOTENCY_KEY"]) {
    assert.throws(() => step("ci.tag", { resourceFiles: { [key]: registry } }), /Reserved/)
  }
  const files = { secretFiles: { CONFIG: npm }, resources: { cpu: 1 } }
  assert.throws(() => exec("x", { argv: ["x"], ...files, env: { CONFIG: "" } }), /Conflicting.*CONFIG/)
  assert.throws(() => exec("x", { argv: ["x"], ...files, resourceFiles: { CONFIG: registry } }), /Conflicting.*CONFIG/)
  assert.throws(() => step("ci.tag", { ...files, resourceFiles: { R: resource("npm-config", "npm/v1") } }), /Conflicting types/)
  const many = Object.fromEntries(Array.from({ length: 16 }, (_, i) => [`R${i}`, registry]))
  assert.throws(() => step("ci.tag", { ...files, resourceFiles: many }), /at most 16/)
  // @ts-expect-error a secret is not a typed resource
  assert.throws(() => step("ci.tag", { resourceFiles: { CONFIG: npm } }), /resource\(\)/)
  // @ts-expect-error a typed resource is not a secret
  assert.throws(() => exec("x", { argv: ["x"], secretFiles: { CONFIG: registry } }), /secret\(\)/)
  assert.throws(() => step("ci.tag", { secretFiles: { CONFIG: { ...npm } } }), /secret\(\)/)
  // @ts-expect-error raw requests cannot be passed to exec
  assert.throws(() => exec("x", { argv: ["x"], bindings: [] }), /raw bindings/)
  for (const name of ["log", "exec", "workspace.exec", "nebula.send", "ci..tag"]) {
    assert.throws(() => step(name, files), /namespaced/)
  }
  // @ts-expect-error even non-literal workspace options cannot supply files
  assert.throws(() => workspace(tree, () => {}, files), /workspace/)
  // @ts-expect-error individual operations cannot supply them either
  const result = await simulate(workspace(tree, ws => ws.exec("x", ["x"], files)))
  assert.equal(result.status, "failed")
  assert.match(String(result.error), /workspace/)
  assertCalls(result, workspace.exec, 0)
})
