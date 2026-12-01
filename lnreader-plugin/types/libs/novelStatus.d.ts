/**
 * Ambient declaration for `@libs/novelStatus`. Values copied from
 * LNReader/lnreader-plugins `src/types/constants.ts` (MIT, Copyright (c) 2021
 * Rajarshee Chatterjee).
 */
declare module '@libs/novelStatus' {
  export const NovelStatus: {
    readonly Unknown: 'Unknown';
    readonly Ongoing: 'Ongoing';
    readonly Completed: 'Completed';
    readonly Licensed: 'Licensed';
    readonly PublishingFinished: 'Publishing Finished';
    readonly Cancelled: 'Cancelled';
    readonly OnHiatus: 'On Hiatus';
    readonly STUB: 'STUB';
    readonly Inactive: 'Inactive';
  };
}
