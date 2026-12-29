// @ts-check
import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';

// https://astro.build/config
export default defineConfig({
	// TODO(hosting): set `site` (and `base`, if the docs live under a sub-path)
	// once it is decided where the docs are hosted. Without `site`, the build
	// works but produces no sitemap and no absolute canonical URLs.
	// site: 'https://docs.example.com',
	devToolbar: { enabled: false },
	integrations: [
		starlight({
			title: 'GitClade',
			customCss: ['./src/styles/docs.css'],
			components: {
				PageTitle: './src/components/PageTitle.astro',
				Hero: './src/components/Hero.astro',
			},
			description:
				'Documentation for GitClade and its command-line tool, clade: many small apps, one Git repository, independent histories.',
			favicon: '/favicon.svg',
			social: [
				{
					icon: 'github',
					label: 'GitHub',
					href: 'https://github.com/SanrachnaLabs/GitClade',
				},
			],
			sidebar: [
				{
					label: 'Start here',
					items: [
						{ label: 'Install', slug: 'start/install' },
						{ label: 'Make your first commit', slug: 'start/quick-start' },
						{ label: 'How GitClade works', slug: 'start/plain-words' },
					],
				},
				{
					label: 'Concepts',
					items: [
						{ label: 'The store and projects', slug: 'concepts/store-and-projects' },
						{ label: 'History and safety', slug: 'concepts/history-and-safety' },
						{ label: 'Templates and forks', slug: 'concepts/templates-and-forks' },
						{ label: 'Owned files and emancipation', slug: 'concepts/owned-files-and-emancipation' },
						{ label: 'Actors and trailers', slug: 'concepts/actors-and-trailers' },
						{ label: 'Agents and concurrency', slug: 'concepts/agents-and-concurrency' },
						{ label: 'Design explainers', slug: 'concepts/explainers' },
					],
				},
				{
					label: 'Guides',
					items: [
						{ label: 'Create and merge a branch', slug: 'guides/branches-and-merges' },
						{ label: 'Fork two apps from a template', slug: 'guides/forks' },
						{ label: 'Update one app from its template', slug: 'guides/taking-updates' },
						{ label: 'Roll out a template fix', slug: 'guides/rollouts' },
						{ label: 'Leaving and rejoining', slug: 'guides/leaving-and-rejoining' },
						{ label: 'Clone one app with plain Git', slug: 'guides/plain-git' },
						{ label: 'Serve projects over HTTPS', slug: 'guides/serving' },
						{ label: 'Getting apps out', slug: 'guides/getting-apps-out' },
						{ label: 'Maintenance', slug: 'guides/maintenance' },
					],
				},
				{
					label: 'Reference',
					items: [
						{ label: 'Global flags', slug: 'reference/global-flags' },
						{
							label: 'Commands',
							items: [
								{ label: 'Store commands', slug: 'reference/commands/store' },
								{ label: 'Project commands', slug: 'reference/commands/projects' },
								{ label: 'Branch commands', slug: 'reference/commands/branches' },
								{ label: 'Version commands', slug: 'reference/commands/versions' },
							],
						},
						{ label: 'Errors', slug: 'reference/errors' },
						{ label: 'JSON output', slug: 'reference/json-output' },
						{ label: 'Exit codes', slug: 'reference/exit-codes' },
						{ label: 'Names and revisions', slug: 'reference/names-and-revisions' },
						{ label: 'Storage layout', slug: 'reference/storage-layout' },
						{ label: 'Environment variables', slug: 'reference/environment' },
					],
				},
				{
					label: 'Project',
					items: [
						{ label: 'Roadmap', slug: 'project/roadmap' },
						{ label: 'FAQ', slug: 'project/faq' },
						{ label: 'How it is tested', slug: 'project/testing' },
						{ label: 'Repository architecture', slug: 'project/architecture' },
						{ label: 'Build and contribute', slug: 'project/contributing' },
						{ label: 'Known issues', slug: 'project/known-issues' },
					],
				},
			],
		}),
	],
});
