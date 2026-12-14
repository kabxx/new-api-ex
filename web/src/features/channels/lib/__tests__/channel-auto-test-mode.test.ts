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

For commercial licensing, please contact support@quantumnous.com
*/
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { channelSchema } from '../../types'
import {
  CHANNEL_FORM_DEFAULT_VALUES,
  channelFormSchema,
  transformChannelToFormDefaults,
  transformFormDataToCreatePayload,
  transformFormDataToUpdatePayload,
} from '../channel-form'

function makeChannel(setting: string) {
  return channelSchema.parse({
    id: 1,
    type: 1,
    key: '',
    status: 1,
    name: 'Test channel',
    created_time: 0,
    test_time: 0,
    response_time: 0,
    balance_updated_time: 0,
    models: 'gpt-4o',
    setting,
  })
}

const createForm = {
  ...CHANNEL_FORM_DEFAULT_VALUES,
  name: 'Test channel',
  key: 'test-key',
  models: 'gpt-4o',
}

describe('automatic channel test request mode', () => {
  test('defaults to streaming on create and when opening a legacy channel', () => {
    const legacyChannel = makeChannel('{}')
    const legacyForm = transformChannelToFormDefaults(legacyChannel)

    assert.equal(legacyForm.auto_test_stream, true)
    assert.equal(createForm.auto_test_stream, true)

    const payload = transformFormDataToCreatePayload(createForm)
    assert.equal(
      JSON.parse(String(payload.channel.setting)).auto_test_stream,
      undefined
    )
  })

  test('keeps a non-streaming choice when creating, reopening, and saving a channel', () => {
    const createPayload = transformFormDataToCreatePayload(
      channelFormSchema.parse({ ...createForm, auto_test_stream: false })
    )
    const channel = makeChannel(String(createPayload.channel.setting))
    const editForm = transformChannelToFormDefaults(channel)
    const editPayload = transformFormDataToUpdatePayload(editForm, channel.id)

    assert.equal(
      JSON.parse(String(createPayload.channel.setting)).auto_test_stream,
      false
    )
    assert.equal(editForm.auto_test_stream, false)
    assert.equal(
      JSON.parse(String(editPayload.setting)).auto_test_stream,
      false
    )
  })

  test('clears the saved non-streaming choice when switching back to streaming', () => {
    const channel = makeChannel('{"auto_test_stream":false}')
    const form = transformChannelToFormDefaults(channel)
    const payload = transformFormDataToUpdatePayload(
      { ...form, auto_test_stream: true },
      channel.id
    )

    assert.equal(
      JSON.parse(String(payload.setting)).auto_test_stream,
      undefined
    )
  })
})
