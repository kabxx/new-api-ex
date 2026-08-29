/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.
*/
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { Channel } from '../../types'
import {
  CHANNEL_FORM_DEFAULT_VALUES,
  channelFormSchema,
  resolveChannelProxyMode,
  transformChannelToFormDefaults,
  transformFormDataToCreatePayload,
  type ChannelFormValues,
} from '../channel-form'

function makeChannel(setting: string): Channel {
  return {
    id: 1,
    type: 1,
    key: '',
    openai_organization: null,
    test_model: null,
    status: 1,
    name: 'test channel',
    weight: 1,
    created_time: 0,
    test_time: 0,
    response_time: 0,
    base_url: null,
    other: '',
    balance: 0,
    balance_updated_time: 0,
    models: 'gpt-4o',
    group: 'default',
    used_quota: 0,
    model_mapping: null,
    status_code_mapping: null,
    priority: 0,
    auto_ban: 1,
    other_info: '',
    tag: null,
    setting,
    param_override: null,
    header_override: null,
    remark: '',
    max_input_tokens: 0,
    channel_info: {
      is_multi_key: false,
      multi_key_size: 0,
      multi_key_status_list: {},
      multi_key_disabled_reason: {},
      multi_key_disabled_time: {},
      multi_key_polling_index: 0,
      multi_key_mode: 'random',
    },
    settings: '{}',
  }
}

function validFormValues(
  overrides: Partial<ChannelFormValues> = {}
): ChannelFormValues {
  return {
    ...CHANNEL_FORM_DEFAULT_VALUES,
    name: 'test channel',
    models: 'gpt-4o',
    ...overrides,
  }
}

describe('channel proxy mode form behavior', () => {
  test('infers custom mode for legacy channels with a proxy address', () => {
    const values = transformChannelToFormDefaults(
      makeChannel('{"proxy":"http://proxy.example:8080"}')
    )

    assert.equal(values.proxy_mode, 'custom')
    assert.equal(values.proxy, 'http://proxy.example:8080')
  })

  test('infers system mode for legacy channels without a proxy address', () => {
    const values = transformChannelToFormDefaults(makeChannel('{}'))

    assert.equal(values.proxy_mode, 'system')
    assert.equal(values.proxy, '')
  })

  test('keeps an explicit direct mode even when a saved proxy is present', () => {
    const values = transformChannelToFormDefaults(
      makeChannel('{"proxy":"http://proxy.example:8080","proxy_mode":"direct"}')
    )

    assert.equal(values.proxy_mode, 'direct')
    assert.equal(values.proxy, 'http://proxy.example:8080')
  })

  test('serializes the selected mode and preserves the saved proxy address', () => {
    const values = validFormValues({
      proxy_mode: 'direct',
      proxy: 'http://proxy.example:8080',
    })
    const payload = transformFormDataToCreatePayload(values)
    const setting = JSON.parse(String(payload.channel.setting)) as Record<
      string,
      unknown
    >

    assert.equal(setting.proxy_mode, 'direct')
    assert.equal(setting.proxy, 'http://proxy.example:8080')
  })

  test('requires a proxy address in specified proxy mode', () => {
    const result = channelFormSchema.safeParse(
      validFormValues({ proxy_mode: 'custom', proxy: '' })
    )

    assert.equal(result.success, false)
    if (!result.success) {
      assert.ok(
        result.error.issues.some((issue) => issue.path.join('.') === 'proxy')
      )
    }
  })

  test('ignores an invalid retained proxy outside specified proxy mode', () => {
    const result = channelFormSchema.safeParse(
      validFormValues({ proxy_mode: 'direct', proxy: 'not a proxy URL' })
    )

    assert.equal(result.success, true)
  })

  test('validates legacy proxy content when no mode is supplied', () => {
    const result = channelFormSchema.safeParse(
      validFormValues({ proxy_mode: undefined, proxy: 'not a proxy URL' })
    )

    assert.equal(result.success, false)
    if (!result.success) {
      assert.ok(
        result.error.issues.some((issue) => issue.path.join('.') === 'proxy')
      )
    }
  })

  test('uses legacy proxy content when no mode is supplied', () => {
    assert.equal(
      resolveChannelProxyMode(undefined, '  http://proxy.example:8080  '),
      'custom'
    )
    assert.equal(resolveChannelProxyMode(undefined, ''), 'system')
  })

  test('normalizes persisted proxy mode values before rendering', () => {
    assert.equal(
      resolveChannelProxyMode(' DIRECT ', 'http://proxy.example:8080'),
      'direct'
    )
  })
})
