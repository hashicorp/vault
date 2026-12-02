/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupRenderingTest } from 'vault/tests/helpers';
import { render } from '@ember/test-helpers';
import hbs from 'htmlbars-inline-precompile';

module('Integration | Component | console/log error', function (hooks) {
  setupRenderingTest(hooks);

  test('it renders', async function (assert) {
    const errorText = 'Error deleting at: sys/foo. URL: v1/sys/foo Code: 404';
    this.set('content', errorText);
    await render(hbs`<Console::LogError @content={{this.content}} />`);
    assert.dom('pre').includesText(errorText);
  });
});
