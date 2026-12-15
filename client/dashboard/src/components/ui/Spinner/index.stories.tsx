import type { Meta, StoryObj } from "@storybook/react-vite";

import { BrailleSpinner, Spinner } from ".";

const meta: Meta<typeof Spinner> = {
  title: "Design System/Spinner",
  component: Spinner,
  tags: ["autodocs"],
};

export default meta;
type Story = StoryObj<typeof Spinner>;

export const Default: Story = {};

/** For terminal-styled surfaces, such as the homepage assistant. */
export const Braille: Story = {
  render: () => (
    <span className="flex gap-2 font-mono text-sm">
      <BrailleSpinner /> Working on it…
    </span>
  ),
};
