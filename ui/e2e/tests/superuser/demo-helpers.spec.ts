/**
 * Copyright IBM Corp. 2026
 * SPDX-License-Identifier: BUSL-1.1
 */

import { expect } from '@playwright/test';
import { HIGHLIGHT_ID, highlightElement, test } from '../../fixtures/demo';
import { isVideoEnabled } from '../../video-config';

// The demo helpers must never change normal test runs; they only draw while a video is being recorded.
// `#${HIGHLIGHT_ID}` targets the helper's own overlay element, not app markup.
test.describe('demo recording helpers', () => {
  test('highlightElement draws nothing and returns at once when not recording', async ({ page }) => {
    test.skip(isVideoEnabled, 'only meaningful outside recordings');
    await page.setContent('<button type="button">Save</button>');
    const started = Date.now();
    await highlightElement(page, page.getByRole('button', { name: 'Save' }));
    expect(Date.now() - started).toBeLessThan(500);
    await expect(page.locator(`#${HIGHLIGHT_ID}`)).toHaveCount(0);
  });

  test('highlightElement outlines the component while recording, then removes the outline', async ({
    page,
  }) => {
    test.skip(!isVideoEnabled, 'only runs while recording (PW_VIDEO set)');
    await page.setContent('<button type="button">Save</button>');
    const done = highlightElement(page, page.getByRole('button', { name: 'Save' }), 1_000);
    await expect(page.locator(`#${HIGHLIGHT_ID}`)).toHaveCount(1);
    await done;
    await expect(page.locator(`#${HIGHLIGHT_ID}`)).toHaveCount(0);
  });

  // A change made of separate pieces (a number field and its unit) needs one tight outline, not the full-width row.
  test('highlightElement draws one outline around every element the locator matches', async ({ page }) => {
    test.skip(!isVideoEnabled, 'only runs while recording (PW_VIDEO set)');
    await page.setContent(`
      <div style="display: flex; width: 900px">
        <input data-part style="width: 100px; margin-left: 40px" />
        <select data-part style="width: 80px; margin-left: 20px"><option>minutes</option></select>
      </div>`);
    const parts = page.locator('[data-part]');
    const first = await parts.first().boundingBox();
    const last = await parts.last().boundingBox();
    const done = highlightElement(page, parts, 1_000);
    const outline = await page.locator(`#${HIGHLIGHT_ID}`).boundingBox();
    if (!first || !last || !outline) throw new Error('Expected the parts and the outline to be visible');
    // The outline adds 6px of padding on each side; it spans the parts, not their 900px parent.
    const top = Math.min(first.y, last.y);
    const bottom = Math.max(first.y + first.height, last.y + last.height);
    expect(outline.x).toBeCloseTo(first.x - 6, 0);
    expect(outline.width).toBeCloseTo(last.x + last.width - first.x + 12, 0);
    expect(outline.y).toBeCloseTo(top - 6, 0);
    expect(outline.height).toBeCloseTo(bottom - top + 12, 0);
    await done;
  });
});
