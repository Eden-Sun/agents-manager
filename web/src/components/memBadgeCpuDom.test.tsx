import test, { after, afterEach, before } from 'node:test'
import assert from 'node:assert/strict'
import { click, mount, setupDom, teardownDom, unmountAll } from '../testing/domHarness'
import { toMemSnapshot } from '../api/normalize'
import { resetStoreForTest, useStore } from '../store/store'

before(setupDom)
after(() => {
  resetStoreForTest()
  teardownDom()
})
afterEach(unmountAll)

const { MemBadge } = await import('./MemBadge')

test('MemBadge 與 MemPopover 顯示整機 CPU%，≥ 85% 標警示色，cpu_pct 為 null 時不顯示 CPU 且不影響記憶體', async () => {
  const realFetch = globalThis.fetch
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ host: 'local', sampled_at: new Date().toISOString(), processes: [] }), { status: 200 })) as unknown as typeof fetch
  try {
    useStore.setState({
      mem: toMemSnapshot({
        total_bytes: 2.4 * 1024 ** 3,
        herdr_bytes: 48 * 1024 ** 2,
        agents_bytes: 2.35 * 1024 ** 3,
        processes: 4,
        projects: [],
        hosts: [
          {
            host: 'local',
            herdr_bytes: 48 * 1024 ** 2,
            agents_bytes: 2.35 * 1024 ** 3,
            total_bytes: 2.4 * 1024 ** 3,
            processes: 4,
            error: null,
            browsers: [],
            machine: { total_bytes: 64 * 1024 ** 3, available_bytes: 57 * 1024 ** 3, cpu_pct: 23.4 },
          },
          {
            host: 'm4p',
            herdr_bytes: 32 * 1024 ** 2,
            agents_bytes: 3.2 * 1024 ** 3,
            total_bytes: 3.3 * 1024 ** 3,
            processes: 3,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * 1024 ** 3, available_bytes: 4 * 1024 ** 3, cpu_pct: 88.2 },
          },
          {
            host: 'nocpu',
            herdr_bytes: 16 * 1024 ** 2,
            agents_bytes: 1024 ** 3,
            total_bytes: 1024 ** 3,
            processes: 2,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * 1024 ** 3, available_bytes: 8 * 1024 ** 3, cpu_pct: null },
          },
        ],
      }),
    } as never)

    const root = await mount(
      <div>
        <MemBadge host="local" />
        <MemBadge host="m4p" />
        <MemBadge host="nocpu" />
      </div>,
    )

    const badges = root.querySelectorAll('.mem-badge')
    assert.equal(badges.length, 3)
    assert.match(badges[0]!.textContent ?? '', /RAM.*2\.4G.*剩 57G.*· CPU 23%/)
    assert.equal(badges[0]!.classList.contains('cpu-hot'), false)

    assert.match(badges[1]!.textContent ?? '', /@m4p.*3\.3G.*剩 4\.0G.*· CPU 88%/)
    assert.equal(badges[1]!.classList.contains('cpu-hot'), true)
    assert.ok(badges[1]!.querySelector('.mem-cpu.hot'))

    assert.match(badges[2]!.textContent ?? '', /@nocpu.*1\.0G.*剩 8\.0G/)
    assert.equal(badges[2]!.querySelector('.mem-cpu'), null)

    await click(root.querySelectorAll('.mem-open')[1]!)
    const popMachine = document.body.querySelector('.mem-pop-machine')
    assert.ok(popMachine)
    assert.match(popMachine.textContent ?? '', /整機 CPU：88%/)
    assert.ok(popMachine.querySelector('.mem-pop-cpu.hot'))
  } finally {
    globalThis.fetch = realFetch
  }
})

test('MemBadge compact：顯示剩餘記憶體與 CPU，低記憶體／高 CPU／雙警示加 ⚠ 與無障礙名稱，缺資料顯示 —', async () => {
  const realFetch = globalThis.fetch
  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ host: 'm4p', sampled_at: new Date().toISOString(), processes: [] }), { status: 200 })) as unknown as typeof fetch
  const GB = 1024 ** 3
  try {
    useStore.setState({
      mem: toMemSnapshot({
        total_bytes: 7.4 * GB,
        herdr_bytes: 0.4 * GB,
        agents_bytes: 7.0 * GB,
        processes: 10,
        projects: [],
        hosts: [
          {
            host: 'local',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 3.8 * GB,
            total_bytes: 4.0 * GB,
            processes: 5,
            error: null,
            browsers: [],
            machine: { total_bytes: 64 * GB, available_bytes: 41 * GB, cpu_pct: 1.2 },
          },
          {
            host: 'm4p',
            herdr_bytes: 0.4 * GB,
            agents_bytes: 7.0 * GB,
            total_bytes: 7.4 * GB,
            processes: 6,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * GB, available_bytes: 6.7 * GB, cpu_pct: 3.1 },
          },
          {
            host: 'low',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 6.0 * GB,
            total_bytes: 6.2 * GB,
            processes: 4,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * GB, available_bytes: 1.8 * GB, cpu_pct: 3.0 },
          },
          {
            host: 'hot',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 3.0 * GB,
            total_bytes: 3.2 * GB,
            processes: 3,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * GB, available_bytes: 6.7 * GB, cpu_pct: 92.4 },
          },
          {
            host: 'both',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 6.0 * GB,
            total_bytes: 6.2 * GB,
            processes: 4,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * GB, available_bytes: 1.8 * GB, cpu_pct: 92.0 },
          },
          {
            host: 'nomach',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 2.0 * GB,
            total_bytes: 2.2 * GB,
            processes: 2,
            error: null,
            browsers: [],
            machine: null,
          },
          {
            host: 'nocpu',
            herdr_bytes: 0.2 * GB,
            agents_bytes: 1.0 * GB,
            total_bytes: 1.2 * GB,
            processes: 2,
            error: null,
            browsers: [],
            machine: { total_bytes: 16 * GB, available_bytes: 8.0 * GB, cpu_pct: null },
          },
        ],
      }),
    } as never)

    const root = await mount(
      <div>
        <MemBadge host="local" compact />
        <MemBadge host="m4p" compact />
        <MemBadge host="low" compact />
        <MemBadge host="hot" compact />
        <MemBadge host="both" compact />
        <MemBadge host="nomach" compact />
        <MemBadge host="nocpu" compact />
      </div>,
    )

    const badges = [...root.querySelectorAll('.mem-badge.compact')]
    const buttons = [...root.querySelectorAll<HTMLButtonElement>('.mem-open')]
    assert.equal(badges.length, 7)

    assert.equal(badges[0]!.textContent, '本機剩41G · CPU 1%')
    assert.equal(badges[1]!.textContent, '@m4p剩6.7G · CPU 3%')
    assert.doesNotMatch(badges[1]!.textContent ?? '', /7\.4G|16G/)
    assert.match(badges[1]!.getAttribute('title') ?? '', /herdr 本身.*410M.*7\.0G/)
    assert.match(badges[1]!.getAttribute('title') ?? '', /剩 6\.7G \/ 共 16G/)

    assert.equal(badges[2]!.textContent, '@low⚠剩1.8G · CPU 3%')
    assert.equal(badges[2]!.classList.contains('mem-low'), true)
    assert.equal(badges[2]!.classList.contains('cpu-hot'), false)
    assert.equal(badges[2]!.querySelector('.mem-warn')?.getAttribute('aria-hidden'), 'true')
    assert.match(buttons[2]!.getAttribute('aria-label') ?? '', /記憶體剩餘不到 15%/)

    assert.equal(badges[3]!.textContent, '@hot剩6.7G · CPU ⚠92%')
    assert.equal(badges[3]!.classList.contains('mem-low'), false)
    assert.equal(badges[3]!.classList.contains('cpu-hot'), true)
    assert.ok(badges[3]!.querySelector('.mem-cpu.hot .mem-warn[aria-hidden="true"]'))
    assert.match(buttons[3]!.getAttribute('aria-label') ?? '', /CPU 使用率達 85% 以上/)

    assert.equal(badges[4]!.textContent, '@both⚠剩1.8G · CPU ⚠92%')
    assert.equal(badges[4]!.classList.contains('mem-low'), true)
    assert.equal(badges[4]!.classList.contains('cpu-hot'), true)
    assert.equal(badges[4]!.querySelectorAll('.mem-warn[aria-hidden="true"]').length, 2)
    assert.match(buttons[4]!.getAttribute('aria-label') ?? '', /記憶體剩餘不到 15%.*CPU 使用率達 85% 以上/)

    assert.equal(badges[5]!.textContent, '@nomach剩— · CPU —')
    assert.doesNotMatch(badges[5]!.textContent ?? '', /2\.2G|0/)

    assert.equal(badges[6]!.textContent, '@nocpu剩8.0G · CPU —')

    await click(buttons[1]!)
    const popTitle = document.body.querySelector('.mem-pop-title')
    const popMachine = document.body.querySelector('.mem-pop-machine')
    assert.match(popTitle?.textContent ?? '', /m4p RAM 7\.4G/)
    assert.match(popMachine?.textContent ?? '', /剩 6\.7G \/ 共 16G/)
    assert.match(popMachine?.textContent ?? '', /已用 9\.3G，其中 herdr 樹 7\.4G/)
  } finally {
    globalThis.fetch = realFetch
  }
})
