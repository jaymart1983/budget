import svelte from 'eslint-plugin-svelte';
import globals from 'globals';
import ts from 'typescript-eslint';

const htmlSinkSyntax = [
	{
		selector: "MemberExpression[computed=true] > Literal[value=/^(innerHTML|outerHTML|insertAdjacentHTML)$/]",
		message: 'Do not use innerHTML, outerHTML, or insertAdjacentHTML.'
	},
	{
		selector:
			"MemberExpression[computed=true] > TemplateLiteral[quasis.0.value.cooked=/^(innerHTML|outerHTML|insertAdjacentHTML)$/]",
		message: 'Do not use innerHTML, outerHTML, or insertAdjacentHTML.'
	},
	{
		selector: "SvelteDirective[kind='Binding'][key.name.name=/^(innerHTML|outerHTML)$/]",
		message: 'Do not bind innerHTML or outerHTML.'
	},
	{
		selector: "Property[key.name=/^(innerHTML|outerHTML|insertAdjacentHTML)$/]",
		message: 'Do not use innerHTML, outerHTML, or insertAdjacentHTML as an object key.'
	},
	{
		selector: "Property > Literal.key[value=/^(innerHTML|outerHTML|insertAdjacentHTML)$/]",
		message: 'Do not use innerHTML, outerHTML, or insertAdjacentHTML as an object key.'
	},
	{
		selector:
			"CallExpression[callee.object.name='Reflect'][callee.property.name=/^(set|defineProperty)$/] > :matches(Literal[value=/^(innerHTML|outerHTML|insertAdjacentHTML)$/], TemplateLiteral[quasis.0.value.cooked=/^(innerHTML|outerHTML|insertAdjacentHTML)$/])",
		message: 'Do not set innerHTML, outerHTML, or insertAdjacentHTML through Reflect.'
	}
];

export default ts.config(
	ts.configs.base,
	...svelte.configs.base,
	{
		files: ['**/*.ts', '**/*.mts', '**/*.cts'],
		languageOptions: {
			parser: ts.parser,
			globals: { ...globals.browser, ...globals.node }
		}
	},
	{
		files: ['**/*.js', '**/*.mjs', '**/*.cjs'],
		languageOptions: {
			globals: { ...globals.browser, ...globals.node }
		}
	},
	{
		files: ['**/*.svelte', '**/*.svelte.ts', '**/*.svelte.js'],
		languageOptions: {
			globals: { ...globals.browser, ...globals.node },
			parserOptions: {
				extraFileExtensions: ['.svelte'],
				parser: ts.parser
			}
		}
	},
	{
		rules: {
			'svelte/no-at-html-tags': 'error',
			'no-restricted-properties': [
				'error',
				{ property: 'innerHTML', message: 'Do not use innerHTML. Use text nodes or Svelte markup.' },
				{ property: 'outerHTML', message: 'Do not use outerHTML. Use text nodes or Svelte markup.' },
				{ property: 'insertAdjacentHTML', message: 'Do not use insertAdjacentHTML.' },
				{ object: 'document', property: 'write', message: 'Do not use document.write.' },
				{ property: 'createContextualFragment', message: 'Do not parse HTML strings.' },
				{ property: 'setHTMLUnsafe', message: 'Do not use setHTMLUnsafe.' },
				{ property: 'parseHTMLUnsafe', message: 'Do not parse HTML strings.' },
				{ property: 'parseFromString', message: 'Do not parse HTML strings.' }
			],
			'no-restricted-syntax': ['error', ...htmlSinkSyntax]
		}
	},
	{
		ignores: ['build/', '.svelte-kit/', 'node_modules/', 'vendor/']
	}
);
