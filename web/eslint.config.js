import js from "@eslint/js";
import svelte from "eslint-plugin-svelte";
import globals from "globals";
import tseslint from "typescript-eslint";

export default tseslint.config(
  {
    ignores: ["dist/**", "node_modules/**", "src/gen/**"],
  },
  js.configs.recommended,
  ...tseslint.configs.recommended,
  ...svelte.configs["flat/recommended"],
  {
    languageOptions: {
      globals: {
        ...globals.browser,
        ...globals.node,
      },
    },
  },
  {
    files: ["**/*.svelte", "**/*.svelte.ts", "**/*.svelte.js"],
    languageOptions: {
      parserOptions: {
        parser: tseslint.parser,
        extraFileExtensions: [".svelte"],
      },
    },
  },
  {
    rules: {
      "@typescript-eslint/no-unused-vars": [
        "error",
        { argsIgnorePattern: "^_", varsIgnorePattern: "^_" },
      ],
      "no-undef": "off",
    },
  },
  {
    files: ["**/MarkdownBody.svelte"],
    rules: {
      "svelte/no-at-html-tags": "off",
    },
  },
  {
    files: ["src/**/*.ts", "src/**/*.svelte"],
    ignores: [
      "src/lib/nodeIcons.ts",
      "src/**/__tests__/**",
      "src/**/*.test.ts",
    ],
    rules: {
      "no-restricted-syntax": [
        "error",
        {
          selector:
            "BinaryExpression[operator=/^[!=]==?$/][right.type='Literal'][right.value='local']:matches([left.type='MemberExpression'][left.property.name='role'], [left.type='ChainExpression'][left.expression.type='MemberExpression'][left.expression.property.name='role'])",
          message:
            "Use isLocalNode() or resolveLocalNodeId() from src/lib/nodeIcons.ts instead of checking node.role === 'local' directly (every zavod serve peer reports role='local').",
        },
        {
          selector:
            "BinaryExpression[operator=/^[!=]==?$/][left.type='Literal'][left.value='local']:matches([right.type='MemberExpression'][right.property.name='role'], [right.type='ChainExpression'][right.expression.type='MemberExpression'][right.expression.property.name='role'])",
          message:
            "Use isLocalNode() or resolveLocalNodeId() from src/lib/nodeIcons.ts instead of checking node.role === 'local' directly (every zavod serve peer reports role='local').",
        },
      ],
    },
  },
);
