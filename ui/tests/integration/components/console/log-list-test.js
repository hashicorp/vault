/**
 * Copyright IBM Corp. 2016, 2025
 * SPDX-License-Identifier: BUSL-1.1
 */

import { module, test } from 'qunit';
import { setupRenderingTest } from 'vault/tests/helpers';
import { render } from '@ember/test-helpers';
import hbs from 'htmlbars-inline-precompile';

module('Integration | Component | console/log list', function (hooks) {
  setupRenderingTest(hooks);

  test('it renders', async function (assert) {
    // Set any properties with this.set('myProperty', 'value');
    // Handle any actions with this.on('myAction', function(val) { ... });
    const listContent = { keys: ['one', 'two'] };
    const expectedText = 'Keys one two';

    this.set('content', listContent);

    await render(hbs`<Console::LogList @content={{this.content}} />`);

    assert.dom('pre').includesText(`${expectedText}`);
  });
});
